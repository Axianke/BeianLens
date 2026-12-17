package icp

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// makeCaptcha builds a synthetic 320x160 "big" image with a flat 60x60 blank
// box at (150,60), and a 60x60 "small" image. Expected solver result = 150-1 = 149.
func makeCaptcha(t *testing.T) (string, string, int64) {
	t.Helper()
	big := image.NewRGBA(image.Rect(0, 0, 320, 160))
	for y := 0; y < 160; y++ {
		for x := 0; x < 320; x++ {
			big.SetRGBA(x, y, color.RGBA{70, 70, 70, 255})
		}
	}
	for y := 60; y < 120; y++ {
		for x := 150; x < 210; x++ {
			big.SetRGBA(x, y, color.RGBA{205, 205, 205, 255})
		}
	}
	small := image.NewRGBA(image.Rect(0, 0, 60, 60))
	for y := 0; y < 60; y++ {
		for x := 0; x < 60; x++ {
			small.SetRGBA(x, y, color.RGBA{uint8((x * 7) % 255), uint8((y * 11) % 255), uint8((x + y) % 255), 255})
		}
	}
	enc := func(img image.Image) string {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	return enc(big), enc(small), 149
}

type mockState struct {
	mu           sync.Mutex
	calls        []string
	seq          int
	fail403      int
	needAuth     int
	pointCalls   int
	checkCalls   int
	queryCalls   int
	infoCalls    int
	expectedX    string
	lastQueryReq map[string]interface{}
}

func (s *mockState) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
	s.seq = 0
	s.fail403 = 0
	s.pointCalls, s.checkCalls, s.queryCalls, s.infoCalls = 0, 0, 0, 0
}

func newMock(t *testing.T, bigB64, smallB64 string, expectedX int64) (*httptest.Server, *mockState) {
	t.Helper()
	st := &mockState{expectedX: fmt.Sprintf("%d", expectedX)}
	writeJSON := func(w http.ResponseWriter, v interface{}) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		st.mu.Lock()
		st.calls = append(st.calls, r.URL.Path)
		st.mu.Unlock()
		switch r.URL.Path {
		case "/api/auth":
			form := map[string]string{}
			for _, kv := range strings.Split(string(body), "&") {
				parts := strings.SplitN(kv, "=", 2)
				if len(parts) == 2 {
					form[parts[0]] = parts[1]
				}
			}
			sum := md5.Sum([]byte("testtest" + form["timeStamp"]))
			if form["authKey"] != hex.EncodeToString(sum[:]) {
				t.Errorf("bad authKey: %v", form)
			}
			if !strings.HasPrefix(r.Header.Get("Cookie"), "__jsluid_s=") {
				t.Errorf("missing jsluid cookie")
			}
			if r.Header.Get("Referer") != Referer || !strings.Contains(r.Header.Get("User-Agent"), "Chrome/133.0.0.0") {
				t.Errorf("missing referer/ua: %v", r.Header)
			}
			st.mu.Lock()
			st.needAuth++
			st.mu.Unlock()
			writeJSON(w, map[string]interface{}{"code": 200, "msg": "操作成功", "params": map[string]interface{}{
				"bussiness": "TOKEN-ABC", "refresh": "R", "expire": 60000}})
		case "/api/image/getCheckImagePoint":
			if r.Header.Get("Token") != "TOKEN-ABC" {
				t.Errorf("point missing token")
			}
			var req struct {
				ClientUID string `json:"clientUid"`
			}
			_ = json.Unmarshal(body, &req)
			if !strings.HasPrefix(req.ClientUID, "point-") {
				t.Errorf("bad clientUid %q", req.ClientUID)
			}
			st.mu.Lock()
			st.seq++
			st.pointCalls++
			key := fmt.Sprintf("challenge-key-%d", st.seq)
			st.mu.Unlock()
			writeJSON(w, map[string]interface{}{"code": 200, "params": map[string]interface{}{
				"smallImage": smallB64, "bigImage": bigB64, "uuid": key, "height": 31}})
		case "/api/image/checkImage":
			if r.Header.Get("Token") != "TOKEN-ABC" {
				t.Errorf("check missing token")
			}
			var req struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			}
			_ = json.Unmarshal(body, &req)
			if !strings.HasPrefix(req.Key, "challenge-key-") {
				t.Errorf("check body key must be challenge uuid, got %q", req.Key)
			}
			if req.Value != st.expectedX {
				t.Errorf("check value = %q, want %q", req.Value, st.expectedX)
			}
			st.mu.Lock()
			st.checkCalls++
			st.mu.Unlock()
			writeJSON(w, map[string]interface{}{"code": 200, "success": true, "msg": "ok", "params": "SIGN-XYZ"})
		case "/api/icpAbbreviateInfo/queryByCondition":
			if r.Header.Get("Token") != "TOKEN-ABC" || r.Header.Get("Sign") != "SIGN-XYZ" ||
				!strings.HasPrefix(r.Header.Get("UUID"), "challenge-key-") ||
				!strings.HasPrefix(r.Header.Get("Cookie"), "__jsluid_s=") {
				t.Errorf("query headers wrong: %v", r.Header)
			}
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("query content-type wrong")
			}
			var req map[string]interface{}
			_ = json.Unmarshal(body, &req)
			st.mu.Lock()
			st.queryCalls++
			if st.fail403 > 0 {
				st.fail403--
				st.mu.Unlock()
				w.WriteHeader(403)
				_, _ = w.Write([]byte("<html>403 WAF blocked</html>"))
				return
			}
			st.lastQueryReq = req
			st.mu.Unlock()
			unit, _ := req["unitName"].(string)
			stStr, _ := req["serviceType"].(string)
			pageNum := 1
			pageSize := 40
			_, _ = fmt.Sscanf(fmt.Sprint(req["pageNum"]), "%d", &pageNum)
			_, _ = fmt.Sscanf(fmt.Sprint(req["pageSize"]), "%d", &pageSize)
			if strings.Contains(unit, "错误") {
				writeJSON(w, map[string]interface{}{"code": 400, "msg": "bad"})
				return
			}
			// Website (serviceType=1) records carry no dataId/serviceName in the real API
			mkItem := func(page int, u string) Item {
				return Item{ServiceName: "", Domain: fmt.Sprintf("page%d.example.com", page),
					LeaderName: "张三", NatureName: "企业", ServiceLicence: fmt.Sprintf("粤B2-2009%04d", page),
					UnitName: u, UpdateRecordTime: "2024-01-01 10:00:00", DataID: 0}
			}
			if unit == "分页企业" {
				pageResult := map[string]interface{}{"pageNum": pageNum, "pageSize": pageSize, "total": 25, "list": []Item{}}
				if pageNum <= 3 {
					pageResult["list"] = []Item{mkItem(pageNum, unit)}
				}
				writeJSON(w, map[string]interface{}{"code": 200, "msg": "操作成功", "params": pageResult})
				return
			}
			if unit == "APP企业" {
				writeJSON(w, map[string]interface{}{"code": 200, "msg": "操作成功", "params": map[string]interface{}{
					"pageNum": pageNum, "pageSize": pageSize, "total": 1, "list": []Item{{
						ServiceName: "", Domain: "", LeaderName: "", NatureName: "企业",
						ServiceLicence: "沪ICP备1号-1A", UnitName: unit, UpdateRecordTime: "2024-01-01", DataID: 555,
					}}}})
				return
			}
			_ = stStr
			writeJSON(w, map[string]interface{}{"code": 200, "msg": "操作成功", "params": map[string]interface{}{
				"pageNum": pageNum, "pageSize": pageSize, "total": 1, "list": []Item{mkItem(1, unit)}}})
		case "/api/icpAbbreviateInfo/queryDetailByAppAndMiniId":
			var req struct {
				DataID      int64  `json:"dataId"`
				ServiceType string `json:"serviceType"`
			}
			_ = json.Unmarshal(body, &req)
			if req.DataID != 555 || r.Header.Get("Sign") != "SIGN-XYZ" {
				t.Errorf("bad info req: %+v headers=%v", req, r.Header)
			}
			st.mu.Lock()
			st.infoCalls++
			st.mu.Unlock()
			writeJSON(w, map[string]interface{}{"code": 200, "params": map[string]string{"serviceName": "测试APP"}})
		case "/ocr":
			writeJSON(w, map[string]interface{}{"code": 200, "data": expectedX, "msg": "识别成功"})
		case "/ocr/ping":
			_, _ = w.Write([]byte("pong"))
		default:
			w.WriteHeader(404)
		}
	})
	_ = mux
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, st
}

func testURLs(base string) *URLs {
	return &URLs{
		Auth:  base + "/api/auth",
		Query: base + "/api/icpAbbreviateInfo/queryByCondition",
		Info:  base + "/api/icpAbbreviateInfo/queryDetailByAppAndMiniId",
		Point: base + "/api/image/getCheckImagePoint",
		Check: base + "/api/image/checkImage",
	}
}

func testService(base string, ocrMode, ocrURL string) *Service {
	client := NewClient(ClientConfig{
		OCRMode: ocrMode, OCRURL: ocrURL, Timeout: 5 * time.Second, SignRetries: 2,
		URLs: testURLs(base),
	})
	return NewService(client, ServiceConfig{
		PageSize: 40, RateMax: 1000, RateWindow: time.Second, SingleRetries: 1, BatchRetries: 1,
		BackoffBase: 5 * time.Millisecond,
	})
}

func TestSolveCaptchaX(t *testing.T) {
	big, small, want := makeCaptcha(t)
	got, err := SolveCaptchaX(big, small)
	if err != nil {
		t.Fatalf("solve failed: %v", err)
	}
	if got != want {
		t.Fatalf("SolveCaptchaX = %d, want %d", got, want)
	}
}

func TestQueryPageProtocolBuiltinOCR(t *testing.T) {
	big, small, x := makeCaptcha(t)
	srv, st := newMock(t, big, small, x)
	svc := testService(srv.URL, "builtin", "")

	res, err := svc.QueryPage(context.Background(), Target{Input: "腾讯", FullName: "腾讯有限公司"}, "1", 1, 40)
	if err != nil {
		t.Fatalf("QueryPage error: %v", err)
	}
	if res.Total != 1 || len(res.List) != 1 || res.List[0].Domain != "page1.example.com" {
		t.Fatalf("unexpected result: %+v", res)
	}
	gotCallOrder := strings.Join(st.calls, ",")
	wantCallOrder := "/api/auth,/api/image/getCheckImagePoint,/api/image/checkImage,/api/icpAbbreviateInfo/queryByCondition"
	if gotCallOrder != wantCallOrder {
		t.Fatalf("call order:\n got %s\nwant %s", gotCallOrder, wantCallOrder)
	}
	// token & sign cached on second query
	if _, err := svc.QueryPage(context.Background(), Target{FullName: "腾讯有限公司"}, "1", 1, 40); err != nil {
		t.Fatalf("second QueryPage error: %v", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.needAuth != 1 || st.pointCalls != 1 || st.checkCalls != 1 {
		t.Fatalf("auth/sign should be cached: auth=%d point=%d check=%d", st.needAuth, st.pointCalls, st.checkCalls)
	}
	if st.queryCalls != 2 {
		t.Fatalf("queryCalls=%d want 2", st.queryCalls)
	}
	if st.lastQueryReq["pageSize"] != "40" || st.lastQueryReq["serviceType"] != "1" {
		t.Fatalf("bad query body: %v", st.lastQueryReq)
	}
}

func TestAPPEnrichmentServiceInfo(t *testing.T) {
	big, small, x := makeCaptcha(t)
	srv, st := newMock(t, big, small, x)
	svc := testService(srv.URL, "builtin", "")
	res, err := svc.QueryPage(context.Background(), Target{FullName: "APP企业"}, "6", 1, 40)
	if err != nil {
		t.Fatalf("QueryPage error: %v", err)
	}
	if len(res.List) != 1 || res.List[0].ServiceName != "测试APP" {
		t.Fatalf("serviceInfo enrichment failed: %+v", res.List)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.infoCalls != 1 {
		t.Fatalf("infoCalls=%d want 1", st.infoCalls)
	}
}

func TestExternalOCRMode(t *testing.T) {
	big, small, x := makeCaptcha(t)
	srv, st := newMock(t, big, small, x)
	svc := testService(srv.URL, "http", srv.URL+"/ocr")
	res, err := svc.QueryPage(context.Background(), Target{FullName: "腾讯有限公司"}, "1", 1, 40)
	if err != nil {
		t.Fatalf("QueryPage error: %v", err)
	}
	if res.Total != 1 {
		t.Fatalf("unexpected total %d", res.Total)
	}
	joined := strings.Join(st.calls, ",")
	if !strings.Contains(joined, "/ocr") {
		t.Fatalf("external ocr not called: %s", joined)
	}
}

func TestRetry403AndPagination(t *testing.T) {
	big, small, x := makeCaptcha(t)
	srv, st := newMock(t, big, small, x)
	client := NewClient(ClientConfig{OCRMode: "builtin", Timeout: 5 * time.Second, SignRetries: 2, URLs: testURLs(srv.URL)})
	svc := NewService(client, ServiceConfig{
		PageSize: 10, RateMax: 1000, RateWindow: time.Second, SingleRetries: 3, BatchRetries: 2,
		BackoffBase: 5 * time.Millisecond, Workers: 2,
	})

	// 403 twice then 200 -> QueryPage (SingleRetries=3 => up to 4 attempts) recovers
	st.mu.Lock()
	st.fail403 = 2
	st.mu.Unlock()
	if _, err := svc.QueryPage(context.Background(), Target{FullName: "腾讯有限公司"}, "1", 1, 10); err != nil {
		t.Fatalf("should recover from 403: %v", err)
	}

	// batch: pagination (25 records / 10 => 3 pages) + one failing company
	rows, errs, err := svc.BatchQuery(context.Background(),
		[]Target{{Input: "分页", FullName: "分页企业"}, {Input: "腾讯", FullName: "腾讯有限公司"}, {Input: "错误", FullName: "错误企业"}},
		[]string{"1"}, nil)
	if err != nil {
		t.Fatalf("BatchQuery error: %v", err)
	}
	if len(rows) != 4 { // 分页企业 3 pages + 腾讯 1
		t.Fatalf("rows=%d want 4: %+v", len(rows), rows)
	}
	if len(errs) != 1 || errs[0].FullName != "错误企业" {
		t.Fatalf("errs=%+v want one for 错误企业", errs)
	}
	// 分页企业 pages 2 & 3 must be fetched (pages 1..3 -> page1..page3.example.com)
	seen := map[string]bool{}
	for _, r := range rows {
		if r.FullName == "分页企业" {
			seen[r.Domain] = true
		}
	}
	for _, d := range []string{"page1.example.com", "page2.example.com", "page3.example.com"} {
		if !seen[d] {
			t.Fatalf("missing page domain %s in %+v", d, rows)
		}
	}
	st.mu.Lock()
	queries := st.queryCalls
	st.mu.Unlock()
	if queries < 4 {
		t.Fatalf("queryCalls=%d too low", queries)
	}
}

func TestBatchProgressAndRateLimiter(t *testing.T) {
	// limiter sanity: 2 tokens per 100ms, take 4 => at least ~80ms
	l := NewLimiter(2, 100*time.Millisecond)
	start := time.Now()
	for i := 0; i < 4; i++ {
		if err := l.Take(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("limiter too fast: %v", elapsed)
	}
}

func TestProxyConfigToString(t *testing.T) {
	cases := []struct {
		p    ProxyConfig
		want string
	}{
		{ProxyConfig{}, ""},
		{ProxyConfig{Enable: false, Host: "1.2.3.4", Port: "8080"}, ""},
		{ProxyConfig{Enable: true, Type: "http", Host: "1.2.3.4", Port: "8080"}, "http://1.2.3.4:8080"},
		{ProxyConfig{Enable: true, Type: "", Host: "proxy.local", Port: "1080"}, "http://proxy.local:1080"},
		{ProxyConfig{Enable: true, Type: "socks5", Host: "proxy.local", Port: "1080", User: "u", Pass: "p"}, "socks5://u:p@proxy.local:1080"},
		{ProxyConfig{Enable: true, Type: "http", Host: "proxy.local", Port: "8080", User: "u"}, "http://u@proxy.local:8080"},
	}
	for _, c := range cases {
		if got := c.p.ToString(); got != c.want {
			t.Fatalf("ToString(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
}

func deadURLs() *URLs {
	return &URLs{
		Auth:  "http://127.0.0.1:1/api/auth",
		Query: "http://127.0.0.1:1/api/icpAbbreviateInfo/queryByCondition",
		Info:  "http://127.0.0.1:1/api/icpAbbreviateInfo/queryDetailByAppAndMiniId",
		Point: "http://127.0.0.1:1/api/image/getCheckImagePoint",
		Check: "http://127.0.0.1:1/api/image/checkImage",
	}
}

// TestProxyRouting verifies the proxy + OCR-proxy switch semantics:
// the ICP endpoints are always routed through the proxy; OCR requests only go
// through the proxy when OCRProxyEnable is true.
func TestProxyRouting(t *testing.T) {
	big, small, x := makeCaptcha(t)
	proxySrv, st := newMock(t, big, small, x) // mock acts as HTTP proxy for absolute-URL requests
	deadOCR := "http://127.0.0.1:1/ocr"
	cfgBase := ServiceConfig{
		PageSize: 40, RateMax: 1000, RateWindow: time.Second, SingleRetries: 1, BatchRetries: 1,
		BackoffBase: 5 * time.Millisecond,
	}

	// OCR proxy OFF: ICP goes through proxy, OCR tries direct -> connection refused -> CheckOCR/query fail
	c1 := NewClient(ClientConfig{
		OCRMode: "http", OCRURL: deadOCR, Timeout: 800 * time.Millisecond, OcrTimeout: 500 * time.Millisecond,
		SignRetries: 1, URLs: deadURLs(), ProxyURL: proxySrv.URL, OCRProxyEnable: false,
	})
	s1 := NewService(c1, cfgBase)
	if err := s1.CheckOCR(context.Background()); err == nil {
		t.Fatalf("OCR direct (no proxy) should fail against dead OCR url")
	}
	if _, err := s1.QueryPage(context.Background(), Target{FullName: "腾讯有限公司"}, "1", 1, 40); err == nil {
		t.Fatalf("query should fail when OCR is not proxied and OCR url is unreachable")
	}

	// OCR proxy ON: both ICP and OCR go through the same proxy -> everything works
	st.mu.Lock()
	st.calls = nil
	st.mu.Unlock()
	c2 := NewClient(ClientConfig{
		OCRMode: "http", OCRURL: deadOCR, Timeout: 2 * time.Second, OcrTimeout: 2 * time.Second,
		SignRetries: 1, URLs: deadURLs(), ProxyURL: proxySrv.URL, OCRProxyEnable: true,
	})
	s2 := NewService(c2, cfgBase)
	if err := s2.CheckOCR(context.Background()); err != nil {
		t.Fatalf("OCR proxy ON CheckOCR failed: %v", err)
	}
	res, err := s2.QueryPage(context.Background(), Target{FullName: "腾讯有限公司"}, "1", 1, 40)
	if err != nil {
		t.Fatalf("OCR proxy ON QueryPage failed: %v", err)
	}
	if res.Total != 1 {
		t.Fatalf("unexpected total %d", res.Total)
	}
	joined := strings.Join(st.calls, ",")
	for _, want := range []string{"/api/auth", "/api/image/getCheckImagePoint", "/api/image/checkImage", "/api/icpAbbreviateInfo/queryByCondition", "/ocr/ping", "/ocr"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("proxy did not receive %s; calls=%s", want, joined)
		}
	}
}
