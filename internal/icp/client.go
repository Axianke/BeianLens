package icp

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ClientConfig configures the ICP protocol client.
type ClientConfig struct {
	OCRMode        string        // "builtin" (default) or "http"
	OCRURL         string        // default http://127.0.0.1:1234 (for http mode)
	OCRAuth        string        // optional "Header: Value"
	Timeout        time.Duration // HTTP timeout, default 10s
	OcrTimeout     time.Duration // default 10s
	ProxyURL       string        // ICP query proxy URL; "" = direct
	OCRProxyEnable bool          // route OCR requests through the same proxy
	SignRetries    int           // internal captcha retries, default 3
	URLs           *URLs         // optional override (tests)
	HTTPClient     *http.Client  // optional override (tests)
}

// Client mirrors backend/core/sdk/client/icp.ICP + OcrClient.
type Client struct {
	http        *http.Client
	ocr         *OCRClient
	ocrMode     string
	signRetries int
	urls        URLs

	mu            sync.Mutex
	token         string
	refresh       string
	tokenExpire   time.Time
	sign          string
	challengeUUID string
	signExpire    time.Time
}

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// fall back to timestamp (should never happen)
		return fmt.Sprintf("%036x", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[:8], b[:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:], b[10:16])
	return string(out[:])
}

func NewClient(cfg ClientConfig) *Client {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	hc := cfg.HTTPClient
	if hc == nil {
		// Clone http.DefaultTransport: default Go TLS stack with HTTP/2 enabled
		// (ForceAttemptHTTP2=true).
		hc = &http.Client{Timeout: timeout, Transport: buildTransport(cfg.ProxyURL)}
	}
	urls := DefaultURLs()
	if cfg.URLs != nil {
		urls = *cfg.URLs
	}
	ocrMode := strings.ToLower(strings.TrimSpace(cfg.OCRMode))
	if ocrMode != "http" {
		ocrMode = "builtin"
	}
	ocrURL := cfg.OCRURL
	if ocrURL == "" {
		ocrURL = DefaultOCRURL
	}
	ocrTimeout := cfg.OcrTimeout
	if ocrTimeout <= 0 {
		ocrTimeout = 10 * time.Second
	}
	// When OCRProxyEnable is set, OCR HTTP requests go through the same proxy;
	// otherwise the OCR client uses a direct connection.
	ocrProxyURL := ""
	if cfg.OCRProxyEnable {
		ocrProxyURL = cfg.ProxyURL
	}
	ocrHTTP := &http.Client{Timeout: ocrTimeout, Transport: buildTransport(ocrProxyURL)}
	signRetries := cfg.SignRetries
	if signRetries <= 0 {
		signRetries = 3
	}
	return &Client{
		http:        hc,
		ocr:         NewOCRClient(ocrURL, cfg.OCRAuth, ocrTimeout, ocrHTTP),
		ocrMode:     ocrMode,
		signRetries: signRetries,
		urls:        urls,
	}
}

// buildTransport clones Go's default transport (keeping ForceAttemptHTTP2=true)
// and optionally attaches an http/https/socks5 proxy.
func buildTransport(proxyURL string) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(proxyURL) != "" {
		if pu, err := url.Parse(strings.TrimSpace(proxyURL)); err == nil && pu.Host != "" {
			tr.Proxy = http.ProxyURL(pu)
		}
	} else {
		tr.Proxy = nil // explicit direct connection
	}
	return tr
}

func (c *Client) OCRMode() string { return c.ocrMode }

// CheckOCR verifies OCR availability (builtin dependencies are always available in Go).
func (c *Client) CheckOCR(ctx context.Context) error {
	if c.ocrMode == "http" {
		return c.ocr.CheckAlive(ctx)
	}
	return nil
}

func (c *Client) baseHeaders() http.Header {
	h := make(http.Header)
	h.Set("Referer", Referer)
	h.Set("User-Agent", UserAgent)
	return h
}

func (c *Client) do(req *http.Request) ([]byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPStatusError{Status: resp.StatusCode, URL: req.URL.String()}
	}
	return body, nil
}

type envelope struct {
	Code   int64           `json:"code"`
	Msg    string          `json:"msg"`
	Params json.RawMessage `json:"params"`
}

func parseEnvelope(body []byte) (*envelope, error) {
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("invalid json response: %w", err)
	}
	if env.Code != 200 {
		return nil, &BizError{Code: env.Code, Msg: env.Msg}
	}
	return &env, nil
}

// FetchToken reproduces (*ICP).FetchToken. Cached until now + params.expire (ms).
func (c *Client) FetchToken(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tokenExpire.IsZero() && !time.Now().After(c.tokenExpire) {
		return nil
	}
	nowMs := time.Now().UnixMilli()
	ts := strconv.FormatInt(nowMs, 10)
	sum := md5.Sum([]byte(AuthSalt + ts))
	form := url.Values{}
	form.Set("authKey", hex.EncodeToString(sum[:]))
	form.Set("timeStamp", ts)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urls.Auth, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header = c.baseHeaders()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("Cookie", "__jsluid_s="+randomUUID())

	body, err := c.do(req)
	if err != nil {
		return err
	}
	env, err := parseEnvelope(body)
	if err != nil {
		return err
	}
	var params struct {
		Bussiness string `json:"bussiness"`
		Refresh   string `json:"refresh"`
		Expire    int64  `json:"expire"`
	}
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return fmt.Errorf("invalid token params: %w", err)
	}
	c.token = params.Bussiness
	c.refresh = params.Refresh
	c.tokenExpire = time.Now().Add(time.Duration(params.Expire) * time.Millisecond)
	return nil
}

func (c *Client) InvalidateToken() {
	c.mu.Lock()
	c.token = ""
	c.tokenExpire = time.Time{}
	c.mu.Unlock()
}

func (c *Client) InvalidateAuth() {
	c.mu.Lock()
	c.token = ""
	c.tokenExpire = time.Time{}
	c.sign = ""
	c.challengeUUID = ""
	c.signExpire = time.Time{}
	c.mu.Unlock()
}

func (c *Client) getChallengeImage(ctx context.Context) (*Challenge, error) {
	payload := struct {
		ClientUID string `json:"clientUid"`
	}{ClientUID: "point-" + randomUUID()}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urls.Point, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header = c.baseHeaders()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Token", c.token)
	body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	env, err := parseEnvelope(body)
	if err != nil {
		return nil, err
	}
	var ch Challenge
	if err := json.Unmarshal(env.Params, &ch); err != nil {
		return nil, fmt.Errorf("invalid challenge params: %w", err)
	}
	return &ch, nil
}

func (c *Client) getSignFromChallengeImage(ctx context.Context, uuidKey, value string) (string, error) {
	payload := struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}{Key: uuidKey, Value: value}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urls.Check, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header = c.baseHeaders()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Token", c.token)
	body, err := c.do(req)
	if err != nil {
		return "", err
	}
	var out struct {
		Code    int64  `json:"code"`
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		Params  string `json:"params"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("invalid checkImage response: %w", err)
	}
	if out.Code != 200 {
		return "", &BizError{Code: out.Code, Msg: out.Msg}
	}
	if !out.Success {
		return "", fmt.Errorf("checkImage success=false: %s", out.Msg)
	}
	return out.Params, nil
}

func (c *Client) solveX(ctx context.Context, bigImage, smallImage string) (int64, error) {
	if c.ocrMode == "http" {
		return c.ocr.GetX(ctx, bigImage, smallImage)
	}
	return SolveCaptchaX(bigImage, smallImage)
}

// FetchSign reproduces (*ICP).FetchSign: challenge -> OCR -> checkImage -> Sign (25s TTL).
func (c *Client) FetchSign(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.signExpire.IsZero() && time.Now().Before(c.signExpire) {
		return nil
	}
	var lastErr error
	for attempt := 0; attempt < c.signRetries; attempt++ {
		challenge, err := c.getChallengeImage(ctx)
		if err != nil {
			if isBizError(err) { // let the service layer refresh the token
				return err
			}
			lastErr = err
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		uuidKey := challenge.UUID
		if uuidKey == "" {
			lastErr = errors.New("challenge response missing uuid field")
			continue
		}
		x, err := c.solveX(ctx, challenge.BigImage, challenge.SmallImage)
		if err != nil {
			lastErr = err
			continue
		}
		sign, err := c.getSignFromChallengeImage(ctx, uuidKey, strconv.FormatInt(x, 10))
		if err != nil {
			if isBizError(err) {
				return err
			}
			lastErr = err
			continue
		}
		c.sign = sign
		c.challengeUUID = uuidKey
		c.signExpire = time.Now().Add(SignTTL)
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("fetch sign failed")
	}
	return fmt.Errorf("获取签名失败: %w", lastErr)
}

func isBizError(err error) bool {
	var be *BizError
	return errors.As(err, &be)
}

// QueryRaw performs one queryByCondition page request (no retry / no rate limit).
func (c *Client) QueryRaw(ctx context.Context, unitName, serviceType string, pageNum, pageSize int64) (*PageResult, error) {
	payload := struct {
		PageNum     string `json:"pageNum"`
		PageSize    string `json:"pageSize"`
		ServiceType string `json:"serviceType"`
		UnitName    string `json:"unitName"`
	}{
		PageNum:     strconv.FormatInt(pageNum, 10),
		PageSize:    strconv.FormatInt(pageSize, 10),
		ServiceType: serviceType,
		UnitName:    unitName,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urls.Query, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	token, sign, cuuid := c.token, c.sign, c.challengeUUID
	c.mu.Unlock()

	req.Header = c.baseHeaders()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "__jsluid_s="+randomUUID())
	req.Header.Set("Token", token)
	req.Header.Set("Sign", sign)
	req.Header.Set("UUID", cuuid)

	body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	env, err := parseEnvelope(body)
	if err != nil {
		return nil, err
	}
	var params struct {
		PageNum  int64  `json:"pageNum"`
		PageSize int64  `json:"pageSize"`
		Total    int64  `json:"total"`
		List     []Item `json:"list"`
	}
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return nil, fmt.Errorf("invalid query params: %w", err)
	}
	res := &PageResult{
		PageNum:  params.PageNum,
		PageSize: params.PageSize,
		Total:    params.Total,
		List:     params.List,
	}
	if res.List == nil {
		res.List = []Item{}
	}
	if res.PageSize > 0 {
		res.Pages = int64(math.Ceil(float64(res.Total) / float64(res.PageSize)))
	}
	return res, nil
}

// ServiceInfo reproduces (*ICP).ServiceInfo (queryDetailByAppAndMiniId).
func (c *Client) ServiceInfo(ctx context.Context, dataID int64, serviceType string) (string, error) {
	payload := struct {
		DataID      int64  `json:"dataId"`
		ServiceType string `json:"serviceType"`
	}{DataID: dataID, ServiceType: serviceType}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urls.Info, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	token, sign, cuuid := c.token, c.sign, c.challengeUUID
	c.mu.Unlock()
	req.Header = c.baseHeaders()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "__jsluid_s="+randomUUID())
	req.Header.Set("Token", token)
	req.Header.Set("Sign", sign)
	req.Header.Set("UUID", cuuid)

	body, err := c.do(req)
	if err != nil {
		return "", err
	}
	env, err := parseEnvelope(body)
	if err != nil {
		return "", err
	}
	var params struct {
		ServiceName string `json:"serviceName"`
	}
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return "", fmt.Errorf("invalid serviceInfo params: %w", err)
	}
	return params.ServiceName, nil
}
