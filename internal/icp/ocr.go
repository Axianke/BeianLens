package icp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// ============================================================================
// Built-in slider captcha solver: integral-image based location of the flat
// blank region in the big image whose size matches the small slider image.
// ============================================================================

const (
	sliderXBias = -1
	strip       = 3
)

type pixImage struct {
	w, h int
	gray []float64 // len w*h
	sat  []float64 // len w*h
}

func decodeCaptchaImage(raw string) (*pixImage, error) {
	raw = strings.TrimSpace(raw)
	for _, p := range []string{"data:image/png;base64,", "data:image/jpeg;base64,"} {
		if strings.HasPrefix(raw, p) {
			raw = raw[len(p):]
			break
		}
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid image data: %w", err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid image data: %w", err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("invalid image data")
	}
	pix := &pixImage{w: w, h: h, gray: make([]float64, w*h), sat: make([]float64, w*h)}
	idx := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r16, g16, b16, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			r := float64(r16 >> 8)
			g := float64(g16 >> 8)
			bl := float64(b16 >> 8)
			pix.gray[idx] = 0.299*r + 0.587*g + 0.114*bl
			pix.sat[idx] = (math.Abs(r-g) + math.Abs(r-bl) + math.Abs(g-bl)) / 3.0
			idx++
		}
	}
	return pix, nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type integral struct {
	w, h int // original image size
	ig   []float64
	ig2  []float64
	isa  []float64
}

func buildIntegral(p *pixImage) *integral {
	iw := p.w + 1
	ih := p.h + 1
	it := &integral{
		w: p.w, h: p.h,
		ig:  make([]float64, iw*ih),
		ig2: make([]float64, iw*ih),
		isa: make([]float64, iw*ih),
	}
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			i := y*p.w + x
			o := (y+1)*iw + (x + 1)
			g := p.gray[i]
			s := p.sat[i]
			it.ig[o] = g + it.ig[o-iw] + it.ig[o-1] - it.ig[o-iw-1]
			it.ig2[o] = g*g + it.ig2[o-iw] + it.ig2[o-1] - it.ig2[o-iw-1]
			it.isa[o] = s + it.isa[o-iw] + it.isa[o-1] - it.isa[o-iw-1]
		}
	}
	return it
}

func rectSum(ii []float64, w, h, x, y, rw, rh int) float64 {
	// w,h are the ORIGINAL image dimensions; the integral array has (w+1)*(h+1)
	// elements, so valid coordinate range is [0, w] x [0, h].
	x1 := clampInt(x, 0, w)
	y1 := clampInt(y, 0, h)
	x2 := clampInt(x+rw, 0, w)
	y2 := clampInt(y+rh, 0, h)
	if x2 <= x1 || y2 <= y1 {
		return 0
	}
	iw := w + 1
	return ii[y2*iw+x2] - ii[y1*iw+x2] - ii[y2*iw+x1] + ii[y1*iw+x1]
}

func rectMean(ii []float64, w, h, x, y, rw, rh int) float64 {
	area := rw * rh
	if area <= 0 {
		return 0
	}
	return rectSum(ii, w, h, x, y, rw, rh) / float64(area)
}

func regionStats(p *pixImage, x, y, rw, rh int) (mean, variance, saturation float64) {
	x1, y1 := x, y
	if x1 < 0 {
		x1 = 0
	}
	if y1 < 0 {
		y1 = 0
	}
	x2, y2 := x+rw, y+rh
	if x2 > p.w {
		x2 = p.w
	}
	if y2 > p.h {
		y2 = p.h
	}
	if x2 <= x1 || y2 <= y1 {
		return 0, 0, 0
	}
	var sumG, sumG2, sumS float64
	for yy := y1; yy < y2; yy++ {
		row := yy * p.w
		for xx := x1; xx < x2; xx++ {
			g := p.gray[row+xx]
			s := p.sat[row+xx]
			sumG += g
			sumG2 += g * g
			sumS += s
		}
	}
	area := float64((y2 - y1) * (x2 - x1))
	mean = sumG / area
	variance = sumG2/area - mean*mean
	saturation = sumS / area
	return
}

func refineBlankRegion(p *pixImage, seedX, seedY, boxW, boxH int) (x, y int, ok bool) {
	bestScore := math.Inf(-1)
	yMin := seedY - 4
	if yMin < 0 {
		yMin = 0
	}
	yMax := p.h - boxH
	if seedY+4 < yMax {
		yMax = seedY + 4
	}
	xMin := seedX - 4
	if xMin < 0 {
		xMin = 0
	}
	xMax := p.w - boxW
	if seedX+4 < xMax {
		xMax = seedX + 4
	}
	if yMin > yMax || xMin > xMax {
		return 0, 0, false
	}
	for yy := yMin; yy <= yMax; yy++ {
		for xx := xMin; xx <= xMax; xx++ {
			mean, variance, saturation := regionStats(p, xx, yy, boxW, boxH)
			if mean < 120 || mean > 245 {
				continue
			}
			if saturation > 20 {
				continue
			}
			score := -(variance * 1.2) - (saturation * 4)
			if score > bestScore {
				bestScore = score
				x, y, ok = xx, yy, true
			}
		}
	}
	return
}

func locateBlankRegion(p *pixImage, boxW, boxH int) (x, y, w, h int, score float64, ok bool) {
	score = math.Inf(-1)
	if boxW <= 0 || boxH <= 0 || boxW > p.w || boxH > p.h {
		return 0, 0, 0, 0, score, false
	}
	it := buildIntegral(p)
	yLo, yHi := strip, p.h-boxH-strip
	xLo, xHi := strip, p.w-boxW-strip
	if yLo > yHi || xLo > xHi {
		return 0, 0, 0, 0, score, false
	}
	bestX, bestY := -1, -1
	for yy := yLo; yy <= yHi; yy++ {
		for xx := xLo; xx <= xHi; xx++ {
			insideMean := rectMean(it.ig, p.w, p.h, xx, yy, boxW, boxH)
			insideVar := rectMean(it.ig2, p.w, p.h, xx, yy, boxW, boxH) - insideMean*insideMean
			insideSat := rectMean(it.isa, p.w, p.h, xx, yy, boxW, boxH)
			if insideMean < 120 || insideMean > 245 {
				continue
			}
			if insideSat > 18 {
				continue
			}
			leftMean := rectMean(it.ig, p.w, p.h, xx-strip, yy, strip, boxH)
			rightMean := rectMean(it.ig, p.w, p.h, xx+boxW, yy, strip, boxH)
			topMean := rectMean(it.ig, p.w, p.h, xx, yy-strip, boxW, strip)
			bottomMean := rectMean(it.ig, p.w, p.h, xx, yy+boxH, boxW, strip)
			borderContrast := math.Abs(insideMean-leftMean) +
				math.Abs(insideMean-rightMean) +
				math.Abs(insideMean-topMean) +
				math.Abs(insideMean-bottomMean)
			sc := borderContrast*4 - insideVar*0.45 - insideSat*3
			if sc > score {
				score = sc
				bestX, bestY = xx, yy
			}
		}
	}
	if bestX < 0 {
		return 0, 0, 0, 0, score, false
	}
	if rx, ry, rok := refineBlankRegion(p, bestX, bestY, boxW, boxH); rok {
		return rx, ry, boxW, boxH, score, true
	}
	return bestX, bestY, boxW, boxH, score, true
}

// SolveCaptchaX locates the slider x coordinate in pure Go.
func SolveCaptchaX(bigB64, smallB64 string) (int64, error) {
	big, err := decodeCaptchaImage(bigB64)
	if err != nil {
		return 0, err
	}
	small, err := decodeCaptchaImage(smallB64)
	if err != nil {
		return 0, err
	}
	x0, _, rw, rh, score, ok := locateBlankRegion(big, small.w, small.h)
	if math.IsInf(score, -1) || (rw == 0 && rh == 0) || !ok {
		return 0, errors.New("failed to locate blank region")
	}
	x := x0 + sliderXBias
	if x < 0 {
		x = 0
	}
	return int64(x), nil
}

// ============================================================================
// External OCR service client: GET /ping -> "pong", POST / with
// {"bigImage","smallImage"} -> {"code":200,"data":x,"msg":""}
// ============================================================================

type OCRClient struct {
	URL     string
	Auth    string
	Timeout time.Duration
	HTTP    *http.Client
}

func NewOCRClient(url, auth string, timeout time.Duration, hc *http.Client) *OCRClient {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	return &OCRClient{URL: strings.TrimRight(url, "/"), Auth: strings.TrimSpace(auth), Timeout: timeout, HTTP: hc}
}

func (o *OCRClient) CheckAlive(ctx context.Context) error {
	if o == nil || o.URL == "" {
		return errors.New("ocr url is empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.URL+"/ping", nil)
	if err != nil {
		return err
	}
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("ocr ping failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != "pong" {
		return fmt.Errorf("ocr service not alive: status=%d body=%q", resp.StatusCode, string(body))
	}
	return nil
}

func (o *OCRClient) GetX(ctx context.Context, bigImage, smallImage string) (int64, error) {
	if o == nil || o.URL == "" {
		return 0, errors.New("ocr url is empty")
	}
	payload, _ := json.Marshal(map[string]string{"bigImage": bigImage, "smallImage": smallImage})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.URL, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.Auth != "" {
		parts := strings.SplitN(o.Auth, ":", 2)
		if len(parts) == 2 {
			req.Header.Set(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
		}
	}
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("ocr request failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return 0, &HTTPStatusError{Status: resp.StatusCode, URL: o.URL}
	}
	var out struct {
		Code int64  `json:"code"`
		Data int64  `json:"data"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("invalid ocr response: %w", err)
	}
	if out.Code != 200 {
		return 0, &BizError{Code: out.Code, Msg: out.Msg}
	}
	return out.Data, nil
}
