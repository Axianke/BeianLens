package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"icpgo/internal/export"
	"icpgo/internal/icp"
	"icpgo/internal/riskbird"
)

//go:embed index.html
var indexHTML []byte

// Config is the persisted tool configuration (icp_go_config.json).
type Config struct {
	RiskbirdCookie string   `json:"riskbird_cookie"`
	RiskbirdDelay  float64  `json:"riskbird_delay"`
	OCRMode        string   `json:"ocr_mode"`
	OCRURL         string   `json:"ocr_url"`
	OCRAuth        string   `json:"ocr_auth"`
	ServiceTypes   []string `json:"service_types"`
	PageSize       int      `json:"page_size"`
	MaxPages       int      `json:"max_pages"`
	RateMax        int      `json:"rate_max"`
	RateWindowMS   int      `json:"rate_window_ms"`
	Workers        int      `json:"workers"`
	SingleRetries  int      `json:"single_retries"`
	BatchRetries   int      `json:"batch_retries"`
	TimeoutSec     int      `json:"timeout_sec"`
	// proxy settings: ICP proxy + OCR proxy switch
	Proxy          icp.ProxyConfig `json:"proxy"`
	OCRProxyEnable bool            `json:"ocr_proxy"`
}

func DefaultConfig() Config {
	return Config{
		RiskbirdCookie: "",
		RiskbirdDelay:  2.0,
		OCRMode:        "builtin",
		OCRURL:         icp.DefaultOCRURL,
		OCRAuth:        "",
		ServiceTypes:   []string{"1", "6", "7", "8"},
		PageSize:       40, // default batch page size
		MaxPages:       0,
		RateMax:        5, // tokens per window (default window: 1000ms)
		RateWindowMS:   1000,
		Workers:        0,
		SingleRetries:  3,  // errorretrynum1
		BatchRetries:   10, // errorretrynum2
		TimeoutSec:     10,
		Proxy:          icp.ProxyConfig{Type: "http"},
		OCRProxyEnable: false,
	}
}

// Progress is the job progress snapshot sent to the UI.
type Progress struct {
	Done   int    `json:"done"`
	Total  int    `json:"total"`
	Text   string `json:"text"`
	Pages  int    `json:"pages"`
	Rows   int    `json:"rows"`
	Errors int    `json:"errors"`
}

// State is the polled snapshot of the current job/results.
type State struct {
	Running       bool                     `json:"running"`
	Kind          string                   `json:"kind"`
	Progress      Progress                 `json:"progress"`
	Completion    []riskbird.CompletionRow `json:"completion"`
	CompletionRan bool                     `json:"completion_ran"`
	ICP           []icp.Row                `json:"icp"`
	Errors        []icp.TaskError          `json:"errors"`
	Logs          []string                 `json:"logs"`
}

type Server struct {
	cfgPath string
	mu      sync.Mutex
	cfg     Config
	state   State
	cancel  context.CancelFunc
	mux     *http.ServeMux
}

func New(cfgPath string) *Server {
	s := &Server{cfgPath: cfgPath, cfg: DefaultConfig()}
	s.loadConfig()
	s.mux = http.NewServeMux()
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) loadConfig() {
	b, err := os.ReadFile(s.cfgPath)
	if err != nil {
		return
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return
	}
	d := DefaultConfig()
	if c.RiskbirdDelay == 0 {
		c.RiskbirdDelay = d.RiskbirdDelay
	}
	if c.OCRMode == "" {
		c.OCRMode = d.OCRMode
	}
	if c.OCRURL == "" {
		c.OCRURL = d.OCRURL
	}
	if len(c.ServiceTypes) == 0 {
		c.ServiceTypes = d.ServiceTypes
	}
	if c.PageSize <= 0 {
		c.PageSize = d.PageSize
	}
	if c.RateMax <= 0 {
		c.RateMax = d.RateMax
	}
	if c.RateWindowMS <= 0 {
		c.RateWindowMS = d.RateWindowMS
	}
	if c.SingleRetries < 0 {
		c.SingleRetries = 0
	}
	if c.BatchRetries < 0 {
		c.BatchRetries = 0
	}
	if c.TimeoutSec <= 0 {
		c.TimeoutSec = d.TimeoutSec
	}
	if c.Proxy.Type == "" {
		c.Proxy.Type = "http"
	}
	s.cfg = c
}

func (s *Server) saveConfig(c Config) {
	s.mu.Lock()
	s.cfg = c
	b, _ := json.MarshalIndent(c, "", "  ")
	_ = os.WriteFile(s.cfgPath, b, 0644)
	s.mu.Unlock()
}

func (s *Server) logLocked(format string, args ...interface{}) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	s.state.Logs = append(s.state.Logs, line)
	if len(s.state.Logs) > 300 {
		s.state.Logs = s.state.Logs[len(s.state.Logs)-300:]
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) routes() {
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})
	s.mux.HandleFunc("/api/config", s.handleConfig)
	s.mux.HandleFunc("/api/state", s.handleState)
	s.mux.HandleFunc("/api/completion", s.handleCompletion)
	s.mux.HandleFunc("/api/completion/select", s.handleCompletionSelect)
	s.mux.HandleFunc("/api/completion/delete", s.handleCompletionDelete)
	s.mux.HandleFunc("/api/icp", s.handleICP)
	s.mux.HandleFunc("/api/stop", s.handleStop)
	s.mux.HandleFunc("/api/clear", s.handleClear)
	s.mux.HandleFunc("/api/ocr_check", s.handleOCRCheck)
	s.mux.HandleFunc("/api/export", s.handleExport)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		cfg := s.cfg
		s.mu.Unlock()
		writeJSON(w, 200, cfg)
	case http.MethodPost:
		var c Config
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			writeErr(w, 400, "invalid json: "+err.Error())
			return
		}
		d := DefaultConfig()
		if c.RiskbirdDelay == 0 {
			c.RiskbirdDelay = d.RiskbirdDelay
		}
		if c.OCRMode != "http" {
			c.OCRMode = "builtin"
		}
		if c.OCRURL == "" {
			c.OCRURL = icp.DefaultOCRURL
		}
		if len(c.ServiceTypes) == 0 {
			c.ServiceTypes = d.ServiceTypes
		}
		if c.PageSize <= 0 {
			c.PageSize = d.PageSize
		}
		if c.RateMax <= 0 {
			c.RateMax = d.RateMax
		}
		if c.RateWindowMS <= 0 {
			c.RateWindowMS = d.RateWindowMS
		}
		if c.SingleRetries < 0 {
			c.SingleRetries = 0
		}
		if c.BatchRetries < 0 {
			c.BatchRetries = 0
		}
		if c.TimeoutSec <= 0 {
			c.TimeoutSec = d.TimeoutSec
		}
		if c.Proxy.Type == "" {
			c.Proxy.Type = "http"
		}
		s.saveConfig(c)
		writeJSON(w, 200, map[string]interface{}{"ok": true, "config": c})
	default:
		w.WriteHeader(405)
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	st := State{
		Running:       s.state.Running,
		Kind:          s.state.Kind,
		Progress:      s.state.Progress,
		Completion:    append([]riskbird.CompletionRow(nil), s.state.Completion...),
		CompletionRan: s.state.CompletionRan,
		ICP:           append([]icp.Row(nil), s.state.ICP...),
		Errors:        append([]icp.TaskError(nil), s.state.Errors...),
		Logs:          append([]string(nil), s.state.Logs...),
	}
	s.mu.Unlock()
	if st.Completion == nil {
		st.Completion = []riskbird.CompletionRow{}
	}
	if st.ICP == nil {
		st.ICP = []icp.Row{}
	}
	if st.Errors == nil {
		st.Errors = []icp.TaskError{}
	}
	if st.Logs == nil {
		st.Logs = []string{}
	}
	writeJSON(w, 200, st)
}

type completionReq struct {
	Names  []string `json:"names"`
	Cookie string   `json:"cookie"`
	Delay  float64  `json:"delay"`
}

func (s *Server) handleCompletion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req completionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	if len(req.Names) == 0 {
		writeErr(w, 400, "没有企业名称")
		return
	}
	if strings.TrimSpace(req.Cookie) == "" {
		writeErr(w, 400, "请填写 RiskBird Cookie")
		return
	}

	s.mu.Lock()
	if s.state.Running {
		s.mu.Unlock()
		writeErr(w, 409, "已有任务在运行")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.state.Running = true
	s.state.Kind = "completion"
	s.state.Completion = nil
	s.state.CompletionRan = false
	s.state.ICP = nil
	s.state.Errors = nil
	s.state.Progress = Progress{Total: len(req.Names), Text: "名称补全 0/" + fmt.Sprint(len(req.Names))}
	s.logLocked("开始名称补全: %d 个名称, 间隔 %.1fs", len(req.Names), req.Delay)
	s.mu.Unlock()

	delay := time.Duration(req.Delay * float64(time.Second))
	go func() {
		defer cancel()
		client := riskbird.NewClient(req.Cookie, 15*time.Second)
		rows := client.Complete(ctx, req.Names, delay, 2, func(done, total int, row riskbird.CompletionRow) {
			s.mu.Lock()
			s.state.Progress.Done = done
			s.state.Progress.Total = total
			s.state.Progress.Text = fmt.Sprintf("名称补全 %d/%d: %s", done, total, row.Input)
			if row.Error != "" {
				s.logLocked("[补全失败] %s -> %s", row.Input, row.Error)
			}
			s.mu.Unlock()
		})
		s.mu.Lock()
		s.state.Completion = rows
		s.state.CompletionRan = true
		s.state.Running = false
		ok, fail := 0, 0
		for _, row := range rows {
			if row.Chosen != "" {
				ok++
			}
			if row.Error != "" {
				fail++
			}
		}
		s.logLocked("名称补全完成: 成功 %d, 失败 %d, 共 %d", ok, fail, len(rows))
		s.state.Progress.Text = fmt.Sprintf("名称补全完成: 成功 %d, 失败 %d, 共 %d", ok, fail, len(rows))
		s.mu.Unlock()
	}()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

type selectReq struct {
	Index   int    `json:"index"`
	Chosen  string `json:"chosen"`
	Website string `json:"website"`
}

func (s *Server) handleCompletionSelect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req selectReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	s.mu.Lock()
	if req.Index < 0 || req.Index >= len(s.state.Completion) {
		s.mu.Unlock()
		writeErr(w, 400, "invalid index")
		return
	}
	s.state.Completion[req.Index].Chosen = req.Chosen
	s.state.Completion[req.Index].Website = req.Website
	s.state.Completion[req.Index].Error = ""
	s.logLocked("改选全称: %s -> %s", s.state.Completion[req.Index].Input, req.Chosen)
	s.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

type deleteCompletionReq struct {
	Indices []int `json:"indices"`
}

// handleCompletionDelete removes selected rows from the completion result so
// they will not be pushed to the ICP query nor exported.
func (s *Server) handleCompletionDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req deleteCompletionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	if len(req.Indices) == 0 {
		writeErr(w, 400, "indices 不能为空")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Running {
		writeErr(w, 409, "任务运行中，暂不能删除")
		return
	}
	n := len(s.state.Completion)
	if n == 0 {
		writeErr(w, 400, "暂无可删除的补全结果")
		return
	}
	drop := make(map[int]bool, len(req.Indices))
	for _, idx := range req.Indices {
		if idx >= 0 && idx < n {
			drop[idx] = true
		}
	}
	if len(drop) == 0 {
		writeErr(w, 400, "索引无效")
		return
	}
	kept := make([]riskbird.CompletionRow, 0, n-len(drop))
	for i, row := range s.state.Completion {
		if !drop[i] {
			kept = append(kept, row)
		}
	}
	deleted := n - len(kept)
	s.state.Completion = kept
	s.logLocked("已删除 %d 条补全结果（剩余 %d 条）", deleted, len(kept))
	writeJSON(w, 200, map[string]interface{}{"ok": true, "deleted": deleted, "remaining": len(kept)})
}

type icpReq struct {
	Targets        []icp.Target    `json:"targets"`
	ServiceTypes   []string        `json:"service_types"`
	PageSize       int             `json:"page_size"`
	MaxPages       int             `json:"max_pages"`
	RateMax        int             `json:"rate_max"`
	RateWindowMS   int             `json:"rate_window_ms"`
	Workers        int             `json:"workers"`
	SingleRetries  int             `json:"single_retries"`
	BatchRetries   int             `json:"batch_retries"`
	OCRMode        string          `json:"ocr_mode"`
	OCRURL         string          `json:"ocr_url"`
	OCRAuth        string          `json:"ocr_auth"`
	TimeoutSec     int             `json:"timeout_sec"`
	Proxy          icp.ProxyConfig `json:"proxy"`
	OCRProxyEnable bool            `json:"ocr_proxy"`
}

func (s *Server) handleICP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req icpReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	if len(req.Targets) == 0 {
		writeErr(w, 400, "没有可查询的企业全称：请先完成名称补全，或在左侧直接输入企业全称")
		return
	}
	if len(req.ServiceTypes) == 0 {
		writeErr(w, 400, "请至少勾选一个备案类型")
		return
	}
	for _, st := range req.ServiceTypes {
		if _, ok := icp.ServiceLabels[st]; !ok {
			writeErr(w, 400, "无效的备案类型: "+st)
			return
		}
	}

	s.mu.Lock()
	if s.state.Running {
		s.mu.Unlock()
		writeErr(w, 409, "已有任务在运行")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	total := len(req.Targets) * len(req.ServiceTypes)
	// Keep the completion table (and logs) intact while running the ICP query,
	// so the user can still review / edit / delete completion rows afterwards.
	s.state.Running = true
	s.state.Kind = "icp"
	s.state.ICP = nil
	s.state.Errors = nil
	s.state.Progress = Progress{Total: total, Text: fmt.Sprintf("ICP 查询 0/%d", total)}
	s.logLocked("开始 ICP 备案查询: %d 个企业 × %d 种类型 | pageSize=%d maxPages=%d rate=%d/%dms workers=%d retry=%d/%d ocr=%s",
		len(req.Targets), len(req.ServiceTypes), req.PageSize, req.MaxPages,
		req.RateMax, req.RateWindowMS, req.Workers, req.SingleRetries, req.BatchRetries, req.OCRMode)
	if purl := req.Proxy.ToString(); purl != "" {
		s.logLocked("ICP 查询代理: %s | OCR 走代理: %v", purl, req.OCRProxyEnable)
	} else {
		s.logLocked("ICP 查询代理未启用（直连）")
	}
	s.mu.Unlock()

	go func() {
		defer cancel()
		timeout := time.Duration(req.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		client := icp.NewClient(icp.ClientConfig{
			OCRMode: req.OCRMode, OCRURL: req.OCRURL, OCRAuth: req.OCRAuth,
			Timeout: timeout, SignRetries: 3,
			ProxyURL:       req.Proxy.ToString(),
			OCRProxyEnable: req.OCRProxyEnable,
		})
		svc := icp.NewService(client, icp.ServiceConfig{
			PageSize: req.PageSize, MaxPages: req.MaxPages,
			RateMax: req.RateMax, RateWindow: time.Duration(req.RateWindowMS) * time.Millisecond,
			Workers: req.Workers, SingleRetries: req.SingleRetries, BatchRetries: req.BatchRetries,
			Logf: func(format string, args ...interface{}) {
				s.mu.Lock()
				s.logLocked(format, args...)
				s.mu.Unlock()
			},
		})
		if err := svc.CheckOCR(ctx); err != nil {
			s.mu.Lock()
			s.logLocked("OCR 检查失败: %v", err)
			s.state.Progress.Text = "OCR 检查失败: " + err.Error()
			s.state.Running = false
			s.mu.Unlock()
			return
		}
		if req.OCRMode == "http" {
			s.mu.Lock()
			s.logLocked("外部 OCR 服务检查通过: %s", req.OCRURL)
			s.mu.Unlock()
		}
		rows, errs, err := svc.BatchQuery(ctx, req.Targets, req.ServiceTypes, func(p icp.Progress) {
			s.mu.Lock()
			s.state.Progress = Progress{Done: p.Done, Total: p.Total, Text: p.Text, Pages: p.Pages, Rows: p.Rows, Errors: p.Errors}
			s.mu.Unlock()
		})
		s.mu.Lock()
		s.state.ICP = rows
		s.state.Errors = errs
		if s.state.ICP == nil {
			s.state.ICP = []icp.Row{}
		}
		if s.state.Errors == nil {
			s.state.Errors = []icp.TaskError{}
		}
		if err != nil && ctx.Err() != nil {
			s.logLocked("ICP 查询已停止")
			s.state.Progress.Text = "已停止"
		} else if err != nil {
			s.logLocked("ICP 查询出错: %v", err)
			s.state.Progress.Text = "出错: " + err.Error()
		} else {
			s.logLocked("ICP 查询完成: %d 条备案记录, %d 个错误", len(rows), len(errs))
			s.state.Progress.Text = fmt.Sprintf("ICP 查询完成: %d 条记录, %d 个错误", len(rows), len(errs))
		}
		s.state.Running = false
		s.mu.Unlock()
	}()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
		s.logLocked("正在停止...")
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

func (s *Server) handleClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	s.mu.Lock()
	if s.state.Running {
		s.mu.Unlock()
		writeErr(w, 409, "任务运行中，无法清空")
		return
	}
	s.state = State{}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

type ocrCheckReq struct {
	OCRMode        string          `json:"ocr_mode"`
	OCRURL         string          `json:"ocr_url"`
	OCRAuth        string          `json:"ocr_auth"`
	Proxy          icp.ProxyConfig `json:"proxy"`
	OCRProxyEnable bool            `json:"ocr_proxy"`
}

func (s *Server) handleOCRCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req ocrCheckReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	client := icp.NewClient(icp.ClientConfig{
		OCRMode: req.OCRMode, OCRURL: req.OCRURL, OCRAuth: req.OCRAuth, Timeout: 10 * time.Second,
		ProxyURL: req.Proxy.ToString(), OCRProxyEnable: req.OCRProxyEnable,
	})
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := client.CheckOCR(ctx); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]interface{}{"ok": true, "mode": client.OCRMode()})
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := strings.ToLower(q.Get("format"))
	which := strings.ToLower(q.Get("which"))
	if format == "" {
		format = "csv"
	}
	if which == "" {
		which = "icp"
	}

	s.mu.Lock()
	comp := append([]riskbird.CompletionRow(nil), s.state.Completion...)
	rows := append([]icp.Row(nil), s.state.ICP...)
	s.mu.Unlock()

	if format == "xlsx" || format == "json" || which == "all" {
		if len(comp) == 0 && len(rows) == 0 {
			writeErr(w, 400, "暂无结果可导出")
			return
		}
	} else if which == "completion" && len(comp) == 0 {
		writeErr(w, 400, "暂无名称补全结果可导出")
		return
	} else if which == "icp" && len(rows) == 0 {
		writeErr(w, 400, "暂无 ICP 备案结果可导出")
		return
	}

	tmp, err := os.CreateTemp("", "icp-export-*")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)

	filename := fmt.Sprintf("icp_%s_%s.%s", which, time.Now().Format("20060102_150405"), format)
	contentType := "application/octet-stream"
	switch format {
	case "json":
		err = export.ExportJSON(tmpPath, comp, rows)
		contentType = "application/json; charset=utf-8"
		filename = fmt.Sprintf("icp_all_%s.json", time.Now().Format("20060102_150405"))
	case "xlsx":
		err = export.ExportXLSX(tmpPath, comp, rows)
		contentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		filename = fmt.Sprintf("icp_all_%s.xlsx", time.Now().Format("20060102_150405"))
	case "csv":
		if which == "completion" {
			err = export.ExportCompletionCSV(tmpPath, comp)
		} else {
			err = export.ExportICPCSV(tmpPath, rows)
		}
		contentType = "text/csv; charset=utf-8"
		filename = fmt.Sprintf("icp_%s_%s.csv", which, time.Now().Format("20060102_150405"))
	default:
		writeErr(w, 400, "unsupported format")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	_, _ = w.Write(data)
}

// Start launches the local HTTP server in a background goroutine and returns
// the server plus the base URL (e.g. http://127.0.0.1:8899/).
func Start(addr string) (*Server, string, error) {
	srv := New(configFilePath())
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	url := "http://" + ln.Addr().String() + "/"
	go func() {
		_ = http.Serve(ln, srv.Handler())
	}()
	return srv, url, nil
}

// OpenBrowser opens the given URL in the system default browser.
func OpenBrowser(url string) { openBrowser(url) }

func configFilePath() string {
	exe, err := os.Executable()
	if err == nil {
		p := filepath.Join(filepath.Dir(exe), "icp_go_config.json")
		if f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0644); err == nil {
			f.Close()
			return p
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".icp_go_config.json")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
