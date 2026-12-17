package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"icpgo/internal/icp"
	"icpgo/internal/riskbird"
)

func TestConfigAndStateAPI(t *testing.T) {
	srv := New(filepath.Join(t.TempDir(), "cfg.json"))
	h := srv.Handler()

	// GET /api/config returns defaults
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rec.Code != 200 {
		t.Fatalf("config GET status=%d", rec.Code)
	}
	var cfg Config
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.PageSize != 40 || cfg.RateMax != 5 || cfg.RateWindowMS != 1000 || cfg.SingleRetries != 3 || cfg.BatchRetries != 10 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// POST /api/config persists
	cfg.PageSize = 20
	cfg.RateMax = 3
	cfg.Proxy = icp.ProxyConfig{Enable: true, Type: "socks5", Host: "1.2.3.4", Port: "1080", User: "u", Pass: "p"}
	cfg.OCRProxyEnable = true
	b, _ := json.Marshal(cfg)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(b)))
	if rec.Code != 200 {
		t.Fatalf("config POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	if srv.cfg.Proxy.ToString() != "socks5://u:p@1.2.3.4:1080" || !srv.cfg.OCRProxyEnable || srv.cfg.PageSize != 20 {
		t.Fatalf("config not applied: %+v", srv.cfg)
	}

	// GET /api/state empty
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var st State
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Running || len(st.ICP) != 0 || len(st.Completion) != 0 {
		t.Fatalf("unexpected state: %+v", st)
	}

	// export with no data -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/export?format=csv&which=icp", nil))
	if rec.Code != 400 {
		t.Fatalf("empty export status=%d", rec.Code)
	}

	// index html served
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("企业名称补全")) {
		t.Fatalf("index not served: %d", rec.Code)
	}
}

func TestICPAndCompletionValidation(t *testing.T) {
	srv := New(filepath.Join(t.TempDir(), "cfg.json"))
	h := srv.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/icp", bytes.NewReader([]byte(`{"targets":[]}`))))
	if rec.Code != 400 {
		t.Fatalf("want 400 for empty targets, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/completion", bytes.NewReader([]byte(`{"names":["a"],"cookie":""}`))))
	if rec.Code != 400 {
		t.Fatalf("want 400 for missing cookie, got %d", rec.Code)
	}
}

func TestCompletionDelete(t *testing.T) {
	srv := New(filepath.Join(t.TempDir(), "cfg.json"))
	h := srv.Handler()
	srv.mu.Lock()
	srv.state.Completion = []riskbird.CompletionRow{
		{Input: "A", Chosen: "A公司"},
		{Input: "B", Chosen: "B公司"},
		{Input: "C", Chosen: "C公司"},
	}
	srv.state.CompletionRan = true
	srv.mu.Unlock()

	post := func(body string) (int, map[string]interface{}) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/completion/delete", bytes.NewReader([]byte(body))))
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// empty indices -> 400
	if code, _ := post(`{"indices":[]}`); code != 400 {
		t.Fatalf("empty indices status=%d want 400", code)
	}
	// delete index 0 and 2 -> keep B
	code, out := post(`{"indices":[0,2]}`)
	if code != 200 || out["deleted"].(float64) != 2 || out["remaining"].(float64) != 1 {
		t.Fatalf("delete status=%d out=%v", code, out)
	}
	srv.mu.Lock()
	if len(srv.state.Completion) != 1 || srv.state.Completion[0].Input != "B" {
		t.Fatalf("unexpected remaining: %+v", srv.state.Completion)
	}
	srv.mu.Unlock()
	// state API reflects deletion
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var st State
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if len(st.Completion) != 1 || st.Completion[0].Input != "B" || !st.CompletionRan {
		t.Fatalf("state after delete: %+v ran=%v", st.Completion, st.CompletionRan)
	}
	// invalid indices -> 400
	if code, _ := post(`{"indices":[9,10]}`); code != 400 {
		t.Fatalf("invalid indices status=%d want 400", code)
	}
	// delete the last row -> remaining 0
	code, out = post(`{"indices":[0]}`)
	if code != 200 || out["remaining"].(float64) != 0 {
		t.Fatalf("delete last status=%d out=%v", code, out)
	}
	// nothing left -> 400
	if code, _ := post(`{"indices":[0]}`); code != 400 {
		t.Fatalf("delete on empty status=%d want 400", code)
	}
}
