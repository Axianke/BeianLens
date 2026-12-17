package riskbird

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRiskMock(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/riskbird-api/newSearch" {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Cookie") != "test-cookie" {
			t.Errorf("bad cookie: %q", r.Header.Get("Cookie"))
		}
		if r.Header.Get("App-Device") != "WEB" || r.Header.Get("Origin") != "https://riskbird.com" {
			t.Errorf("bad headers: %v", r.Header)
		}
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		kw, _ := body["searchKey"].(string)
		keys = append(keys, kw)
		w.Header().Set("Content-Type", "application/json")
		switch kw {
		case "频繁":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 1001, "data": map[string]interface{}{"state": "operation:too:fast"}})
		case "报错":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 40000, "success": false, "msg": "系统异常"})
		case "不存在":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 20000, "success": true, "data": map[string]interface{}{"list": []interface{}{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 20000, "success": true, "data": map[string]interface{}{
				"list": []map[string]string{
					{"entName": kw + "有限公司", "website": "https://x.example.com"},
					{"entName": kw + "科技有限公司", "website": ""},
				}}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &keys
}

func TestRiskBirdSearchAndComplete(t *testing.T) {
	srv, _ := newRiskMock(t)
	c := NewClient("test-cookie", 5*time.Second)
	c.URL = srv.URL + "/riskbird-api/newSearch"

	cands, err := c.Search(context.Background(), "腾讯")
	if err != nil || len(cands) != 2 || cands[0].Name != "腾讯有限公司" || cands[0].Website != "https://x.example.com" {
		t.Fatalf("Search got %+v err %v", cands, err)
	}
	if _, err := c.Search(context.Background(), "频繁"); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("want ErrRateLimit, got %v", err)
	}
	if _, err := c.Search(context.Background(), "报错"); err == nil || !strings.Contains(err.Error(), "系统异常") {
		t.Fatalf("want 系统异常, got %v", err)
	}
	if cands, err := c.Search(context.Background(), "不存在"); err != nil || len(cands) != 0 {
		t.Fatalf("empty search got %+v err %v", cands, err)
	}

	rows := c.Complete(context.Background(), []string{"腾讯", "不存在", "报错", "频繁"}, 0, 0, nil)
	if len(rows) != 4 {
		t.Fatalf("rows=%d want 4", len(rows))
	}
	if rows[0].Chosen != "腾讯有限公司" || rows[0].Website != "https://x.example.com" || len(rows[0].Candidates) != 2 {
		t.Fatalf("row0 unexpected: %+v", rows[0])
	}
	if rows[1].Chosen != "" || rows[1].Error != "" {
		t.Fatalf("row1 unexpected: %+v", rows[1])
	}
	if !strings.Contains(rows[2].Error, "系统异常") {
		t.Fatalf("row2 unexpected: %+v", rows[2])
	}
	if !strings.Contains(rows[3].Error, "频繁") {
		t.Fatalf("row3 unexpected: %+v", rows[3])
	}
}

func TestLoadCookieFromConfig(t *testing.T) {
	dir := t.TempDir()
	jp := filepath.Join(dir, "cfg.json")
	_ = os.WriteFile(jp, []byte(`{"cookie":"abc=1"}`), 0644)
	if got, err := LoadCookieFromConfig(jp); err != nil || got != "abc=1" {
		t.Fatalf("json config got %q err %v", got, err)
	}
	yp := filepath.Join(dir, "cfg.yaml")
	_ = os.WriteFile(yp, []byte("cookie: 'token=xyz; app-device=WEB;'\nother: 1\n"), 0644)
	if got, err := LoadCookieFromConfig(yp); err != nil || got != "token=xyz; app-device=WEB;" {
		t.Fatalf("yaml config got %q err %v", got, err)
	}
	tp := filepath.Join(dir, "tok.yaml")
	_ = os.WriteFile(tp, []byte("token: T123\n"), 0644)
	if got, err := LoadCookieFromConfig(tp); err != nil || !strings.Contains(got, "token=T123") {
		t.Fatalf("token fallback got %q err %v", got, err)
	}
	bp := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bp, []byte(`{"foo":"bar"}`), 0644)
	if _, err := LoadCookieFromConfig(bp); err == nil {
		t.Fatalf("want error for missing cookie")
	}
}
