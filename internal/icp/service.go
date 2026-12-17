package icp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// ServiceConfig configures the query engine.
type ServiceConfig struct {
	PageSize      int           // page size per query (default 40)
	RateMax       int           // 单位时间并发量 / max requests per window (default 5)
	RateWindow    time.Duration // 单位时间 (default 1s)
	SingleRetries int           // errorretrynum1, default 3
	BatchRetries  int           // errorretrynum2, default 10
	MaxPages      int           // 0 = all pages
	Workers       int           // 0 = auto (based on sqrt of initial tasks)
	BackoffBase   time.Duration // default 500ms (cenkalti/backoff default initial interval)
	Logf          func(format string, args ...interface{})
}

func (c *ServiceConfig) normalize() {
	if c.PageSize <= 0 {
		c.PageSize = 40
	}
	if c.RateMax <= 0 {
		c.RateMax = 5
	}
	if c.RateWindow <= 0 {
		c.RateWindow = time.Second
	}
	// 0 is a valid value ("no retries"); negative values are clamped to 0.
	// Defaults (3 / 10) are provided by the UI config and CLI callers.
	if c.SingleRetries < 0 {
		c.SingleRetries = 0
	}
	if c.BatchRetries < 0 {
		c.BatchRetries = 0
	}
	if c.Workers < 0 {
		c.Workers = 0
	}
	if c.MaxPages < 0 {
		c.MaxPages = 0
	}
	if c.BackoffBase <= 0 {
		c.BackoffBase = 500 * time.Millisecond
	}
}

// Target is one company to query: Input is the original (possibly short) name,
// FullName is the adopted full name used as unitName.
type Target struct {
	Input    string `json:"input"`
	FullName string `json:"full_name"`
}

// Progress is reported to CLI / Web UI.
type Progress struct {
	Done   int    `json:"done"`
	Total  int    `json:"total"`
	Text   string `json:"text"`
	Pages  int    `json:"pages"`
	Rows   int    `json:"rows"`
	Errors int    `json:"errors"`
}

type task struct {
	target      Target
	serviceType string
	page        int64
	primary     bool
	attempts    int
}

// Service implements authentication caching, rate limiting, retries and batch scheduling.
type Service struct {
	client  *Client
	limiter *Limiter
	cfg     ServiceConfig

	authMu sync.Mutex
}

func NewService(client *Client, cfg ServiceConfig) *Service {
	cfg.normalize()
	return &Service{
		client:  client,
		limiter: NewLimiter(cfg.RateMax, cfg.RateWindow),
		cfg:     cfg,
	}
}

func (s *Service) logf(format string, args ...interface{}) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// ---------------------------------------------------------------------------
// backoff / retry helpers (cenkalti/backoff-like: 500ms * 1.5^n, ±25% jitter, cap 10s)
// ---------------------------------------------------------------------------

func (s *Service) backoffDuration(attempt int) time.Duration {
	d := float64(s.cfg.BackoffBase) * math.Pow(1.5, float64(attempt))
	if d > float64(10*time.Second) {
		d = float64(10 * time.Second)
	}
	// jitter ±25%
	jitter := (rand.Float64()*0.5 - 0.25) * d
	res := time.Duration(d + jitter)
	if res < time.Millisecond {
		res = time.Millisecond
	}
	return res
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retry calls fn until it succeeds or retries are exhausted.
// tries = 1 + retries (i.e. SingleRetries means "重试次数").
func (s *Service) retry(ctx context.Context, retries int, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if !Retryable(err) || attempt == retries {
			break
		}
		if err := sleepCtx(ctx, s.backoffDuration(attempt)); err != nil {
			return err
		}
	}
	return lastErr
}

// ---------------------------------------------------------------------------
// auth (checkAuth -> fetchToken, fetchSign; each consumes limiter tokens)
// ---------------------------------------------------------------------------

func (s *Service) fetchTokenLocked(ctx context.Context) error {
	return s.retry(ctx, s.cfg.SingleRetries, func() error {
		if err := s.limiter.Take(ctx); err != nil {
			return err
		}
		return s.client.FetchToken(ctx) // early-returns while cached (still consumes a Take)
	})
}

func (s *Service) fetchSignLocked(ctx context.Context) error {
	return s.retry(ctx, s.cfg.SingleRetries, func() error {
		if err := s.limiter.Take(ctx); err != nil {
			return err
		}
		err := s.client.FetchSign(ctx) // early-returns while cached (still consumes a Take)
		if err != nil {
			var be *BizError
			if errors.As(err, &be) {
				// On BizError re-fetch the token and retry
				s.client.InvalidateToken()
				if terr := s.fetchTokenLocked(ctx); terr != nil {
					return terr
				}
			}
		}
		return err
	})
}

// CheckAuth mirrors service/icp.(*Service).checkAuth (serialized by a mutex).
func (s *Service) CheckAuth(ctx context.Context) error {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if err := s.fetchTokenLocked(ctx); err != nil {
		return err
	}
	return s.fetchSignLocked(ctx)
}

// CheckOCR checks the OCR backend (external /ping, or builtin no-op).
func (s *Service) CheckOCR(ctx context.Context) error {
	return s.client.CheckOCR(ctx)
}

// ---------------------------------------------------------------------------
// single page query (checkAuth -> Take -> Query -> serviceInfo)
// ---------------------------------------------------------------------------

func (s *Service) serviceInfoItem(ctx context.Context, dataID int64, serviceType string) (string, error) {
	var name string
	err := s.retry(ctx, s.cfg.SingleRetries, func() error {
		if err := s.limiter.Take(ctx); err != nil {
			return err
		}
		if err := s.CheckAuth(ctx); err != nil {
			return err
		}
		n, err := s.client.ServiceInfo(ctx, dataID, serviceType)
		if err != nil {
			return err
		}
		name = n
		return nil
	})
	return name, err
}

func (s *Service) queryPageOnce(ctx context.Context, target Target, serviceType string, page, pageSize int64) (*PageResult, error) {
	if err := s.CheckAuth(ctx); err != nil {
		return nil, err
	}
	if err := s.limiter.Take(ctx); err != nil {
		return nil, err
	}
	res, err := s.client.QueryRaw(ctx, target.FullName, serviceType, page, pageSize)
	if err != nil {
		return nil, err
	}
	// Every item with DataID != 0 gets its ServiceName enriched through
	// queryDetailByAppAndMiniId.
	for i := range res.List {
		if res.List[i].DataID == 0 {
			continue
		}
		name, err := s.serviceInfoItem(ctx, res.List[i].DataID, serviceType)
		if err != nil {
			s.logf("[warn] serviceInfo dataId=%d failed: %v", res.List[i].DataID, err)
			continue
		}
		res.List[i].ServiceName = name
	}
	return res, nil
}

// QueryPage queries one page with single-query retries (errorretrynum1).
func (s *Service) QueryPage(ctx context.Context, target Target, serviceType string, page, pageSize int64) (*PageResult, error) {
	if pageSize <= 0 {
		pageSize = int64(s.cfg.PageSize)
	}
	var out *PageResult
	err := s.retry(ctx, s.cfg.SingleRetries, func() error {
		res, err := s.queryPageOnce(ctx, target, serviceType, page, pageSize)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// batch engine (worker pool + shared limiter + dynamic remaining-page tasks)
// ---------------------------------------------------------------------------

type taskQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []task
	active int
}

func newTaskQueue() *taskQueue {
	q := &taskQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *taskQueue) add(t task) {
	q.mu.Lock()
	q.items = append(q.items, t)
	q.mu.Unlock()
	q.cond.Signal()
}

// next blocks until a task is available, or returns ok=false when all work is done.
func (q *taskQueue) next() (task, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && q.active > 0 {
		q.cond.Wait()
	}
	if len(q.items) == 0 && q.active == 0 {
		return task{}, false
	}
	t := q.items[0]
	q.items = q.items[1:]
	q.active++
	return t, true
}

func (q *taskQueue) done() {
	q.mu.Lock()
	q.active--
	if q.active == 0 {
		q.cond.Broadcast()
	}
	q.mu.Unlock()
}

// BatchQuery queries many targets × service types:
//   - pageSize 40 (default)
//   - global token-bucket rate limiter (default 5 / 1s) shared by every operation
//   - checkAuth (fetchToken + fetchSign) before each page query (each step Takes a token)
//   - worker pool (auto = based on sqrt of tasks)
//   - remaining pages enqueued as new tasks (addRemainPage)
//   - single-query retries (errorretrynum1) and task-level retries (errorretrynum2)
func (s *Service) BatchQuery(ctx context.Context, targets []Target, serviceTypes []string, onProgress func(Progress)) ([]Row, []TaskError, error) {
	if len(targets) == 0 || len(serviceTypes) == 0 {
		return nil, nil, errors.New("empty targets or service types")
	}
	for _, st := range serviceTypes {
		if _, ok := ServiceLabels[st]; !ok {
			return nil, nil, fmt.Errorf("invalid service_type: %s", st)
		}
	}

	q := newTaskQueue()
	initial := 0
	for _, t := range targets {
		for _, st := range serviceTypes {
			q.add(task{target: t, serviceType: st, page: 1, primary: true})
			initial++
		}
	}

	workers := s.cfg.Workers
	if workers <= 0 {
		// Derive concurrency from sqrt(total initial tasks).
		workers = int(math.Floor(math.Sqrt(float64(initial))))
		if workers < 1 {
			workers = 1
		}
		if workers > 8 {
			workers = 8
		}
	}
	if workers > initial {
		workers = initial
	}

	var (
		mu       sync.Mutex
		rows     []Row
		errs     []TaskError
		done     int
		pages    int
		rowCount int
	)

	report := func(text string) {
		if onProgress == nil {
			return
		}
		mu.Lock()
		p := Progress{Done: done, Total: initial, Text: text, Pages: pages, Rows: rowCount, Errors: len(errs)}
		mu.Unlock()
		onProgress(p)
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				t, ok := q.next()
				if !ok {
					return
				}
				s.processTask(ctx, t, q, &mu, &rows, &errs, &done, &pages, &rowCount, report)
				q.done()
			}
		}()
	}
	wg.Wait()

	if ctx.Err() != nil {
		return rows, errs, ctx.Err()
	}

	// stable ordering: full name / service type / dataId / domain
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].FullName != rows[j].FullName {
			return rows[i].FullName < rows[j].FullName
		}
		if rows[i].ServiceType != rows[j].ServiceType {
			return rows[i].ServiceType < rows[j].ServiceType
		}
		if rows[i].DataID != rows[j].DataID {
			return rows[i].DataID < rows[j].DataID
		}
		return rows[i].Domain < rows[j].Domain
	})
	report("done")
	return rows, errs, nil
}

func (s *Service) processTask(ctx context.Context, t task, q *taskQueue,
	mu *sync.Mutex, rows *[]Row, errs *[]TaskError, done, pages, rowCount *int, report func(string)) {

	label := ServiceLabels[t.serviceType]
	res, err := s.QueryPage(ctx, t.target, t.serviceType, t.page, int64(s.cfg.PageSize))
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// task-level retries (errorretrynum2): re-enqueue with backoff
		if t.attempts < s.cfg.BatchRetries {
			t.attempts++
			s.logf("[retry %d/%d] %s · %s · page %d: %v", t.attempts, s.cfg.BatchRetries,
				t.target.FullName, label, t.page, err)
			if sleepCtx(ctx, s.backoffDuration(t.attempts)) == nil {
				q.add(t)
			}
			return
		}
		s.logf("[error] %s · %s · page %d: %v", t.target.FullName, label, t.page, err)
		mu.Lock()
		*errs = append(*errs, TaskError{
			Input:            t.target.Input,
			FullName:         t.target.FullName,
			ServiceType:      t.serviceType,
			ServiceTypeLabel: label,
			Error:            err.Error(),
		})
		if t.primary {
			*done++
		}
		mu.Unlock()
		report(fmt.Sprintf("%s · %s 失败", t.target.FullName, label))
		return
	}

	mu.Lock()
	for _, it := range res.List {
		*rows = append(*rows, Row{
			Input:            t.target.Input,
			FullName:         t.target.FullName,
			ServiceType:      t.serviceType,
			ServiceTypeLabel: label,
			ServiceName:      it.ServiceName,
			Domain:           it.Domain,
			ServiceLicence:   it.ServiceLicence,
			MainLicence:      it.MainLicence,
			UnitName:         it.UnitName,
			NatureName:       it.NatureName,
			LeaderName:       it.LeaderName,
			UpdateRecordTime: it.UpdateRecordTime,
			DataID:           it.DataID,
		})
	}
	*rowCount += len(res.List)
	*pages++
	text := fmt.Sprintf("%s · %s 第%d页 %d条", t.target.FullName, label, t.page, len(res.List))
	if t.primary {
		*done++
		// remaining pages as new tasks
		if t.page == 1 && res.Pages > 1 {
			limit := res.Pages
			if s.cfg.MaxPages > 0 && int64(s.cfg.MaxPages) < limit {
				limit = int64(s.cfg.MaxPages)
			}
			for p := int64(2); p <= limit; p++ {
				q.add(task{target: t.target, serviceType: t.serviceType, page: p, primary: false})
			}
		}
		text = fmt.Sprintf("%s · %s total=%d pages=%d", t.target.FullName, label, res.Total, res.Pages)
	}
	mu.Unlock()
	report(text)
}
