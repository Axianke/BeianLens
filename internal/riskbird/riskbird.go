package riskbird

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	DefaultURL = "https://riskbird.com/riskbird-api/newSearch"
	UserAgent  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)

// ErrRateLimit mirrors data.state == "operation:too:fast".
var ErrRateLimit = errors.New("riskbird: 操作过于频繁")

type Candidate struct {
	Name    string `json:"name"`
	Website string `json:"website"`
}

type Client struct {
	HTTP    *http.Client
	URL     string
	Cookie  string
	Timeout time.Duration
}

func NewClient(cookie string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &Client{
		HTTP:    &http.Client{Timeout: timeout},
		URL:     DefaultURL,
		Cookie:  strings.TrimSpace(cookie),
		Timeout: timeout,
	}
}

// Search calls RiskBird newSearch (same payload/headers as name.py).
func (c *Client) Search(ctx context.Context, keyword string) ([]Candidate, error) {
	payload := map[string]interface{}{
		"queryType":           "1",
		"searchKey":           keyword,
		"pageNo":              1,
		"range":               10,
		"selectConditionData": `{"status":"","sort_field":"","keyword_fields":""}`,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Host = "riskbird.com"
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("App-Device", "WEB")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://riskbird.com")
	req.Header.Set("Referer", "https://riskbird.com/search/company")
	req.Header.Set("Accept-Language", "zh-CN,zh-TW;q=0.9,zh;q=0.8")
	req.Header.Set("Cookie", c.Cookie)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("riskbird 请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("riskbird HTTP %d", resp.StatusCode)
	}
	var out struct {
		Code    int    `json:"code"`
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		Data    struct {
			State string `json:"state"`
			List  []struct {
				EntName string `json:"entName"`
				Website string `json:"website"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("riskbird 响应不是合法 JSON")
	}
	if out.Data.State == "operation:too:fast" {
		return nil, ErrRateLimit
	}
	if out.Code != 20000 || !out.Success {
		msg := out.Msg
		if msg == "" {
			msg = "RiskBird 查询失败"
		}
		return nil, errors.New(msg)
	}
	cands := make([]Candidate, 0, len(out.Data.List))
	for _, item := range out.Data.List {
		if item.EntName == "" {
			continue
		}
		cands = append(cands, Candidate{Name: item.EntName, Website: item.Website})
	}
	return cands, nil
}

// LoadCookieFromConfig loads name.py style config (.json, or simple .yaml/.yml
// containing a "cookie:" line). Falls back to a token field as "token=...; app-device=WEB;".
func LoadCookieFromConfig(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("读取配置文件失败: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	// JSON
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var m map[string]interface{}
		if err := json.Unmarshal(trimmed, &m); err != nil {
			return "", fmt.Errorf("解析 JSON 配置失败: %w", err)
		}
		if v, ok := m["cookie"].(string); ok && v != "" {
			return v, nil
		}
		if v, ok := m["token"].(string); ok && v != "" {
			return "token=" + v + "; app-device=WEB;", nil
		}
		return "", errors.New("配置文件中缺少 'cookie' 字段")
	}
	// simple YAML: key: value lines
	var cookie, token string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(parts[0]))
		v := strings.TrimSpace(parts[1])
		v = strings.Trim(v, `"'`)
		switch k {
		case "cookie":
			cookie = v
		case "token":
			token = v
		}
	}
	if cookie != "" {
		return cookie, nil
	}
	if token != "" {
		return "token=" + token + "; app-device=WEB;", nil
	}
	return "", errors.New("配置文件中缺少 'cookie' 字段")
}

// CompletionRow mirrors the Python GUI's completion result row.
type CompletionRow struct {
	Input      string      `json:"input"`
	Candidates []Candidate `json:"candidates"`
	Chosen     string      `json:"chosen"`
	Website    string      `json:"website"`
	Error      string      `json:"error"`
}

// Complete queries RiskBird for each name sequentially with interval delay.
func (c *Client) Complete(ctx context.Context, names []string, delay time.Duration,
	rateLimitRetries int, onProgress func(done, total int, row CompletionRow)) []CompletionRow {

	if rateLimitRetries < 0 {
		rateLimitRetries = 0
	}
	rows := make([]CompletionRow, 0, len(names))
	total := len(names)
	for i, raw := range names {
		if ctx.Err() != nil {
			break
		}
		row := CompletionRow{Input: raw}
		attempts := 0
		for {
			if ctx.Err() != nil {
				break
			}
			cands, err := c.Search(ctx, raw)
			if err == nil {
				row.Candidates = cands
				if len(cands) > 0 {
					row.Chosen = cands[0].Name
					row.Website = cands[0].Website
				}
				break
			}
			if errors.Is(err, ErrRateLimit) {
				attempts++
				if attempts > rateLimitRetries {
					row.Error = fmt.Sprintf("操作过于频繁（已重试 %d 次）", rateLimitRetries)
					break
				}
				base := delay
				if base < time.Second {
					base = time.Second
				}
				if !sleepCtx(ctx, base*time.Duration(attempts)) {
					break
				}
				continue
			}
			row.Error = err.Error()
			break
		}
		rows = append(rows, row)
		if onProgress != nil {
			onProgress(i+1, total, row)
		}
		if i < total-1 && delay > 0 {
			if !sleepCtx(ctx, delay) {
				break
			}
		}
	}
	return rows
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
