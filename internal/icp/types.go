package icp

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Endpoints / constants for the MIIT ICP filing query API.
const (
	Referer       = "https://beian.miit.gov.cn/"
	AuthURL       = "https://hlwicpfwc.miit.gov.cn/icpproject_query/api/auth"
	QueryURL      = "https://hlwicpfwc.miit.gov.cn/icpproject_query/api/icpAbbreviateInfo/queryByCondition"
	InfoURL       = "https://hlwicpfwc.miit.gov.cn/icpproject_query/api/icpAbbreviateInfo/queryDetailByAppAndMiniId"
	PointURL      = "https://hlwicpfwc.miit.gov.cn/icpproject_query/api/image/getCheckImagePoint"
	CheckURL      = "https://hlwicpfwc.miit.gov.cn/icpproject_query/api/image/checkImage"
	UserAgent     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"
	AuthSalt      = "testtest"
	SignTTL       = 25 * time.Second
	DefaultOCRURL = "http://127.0.0.1:1234"
)

// ServiceTypes accepted by queryByCondition (model/icp/service_type.go).
var ServiceTypes = []string{"1", "6", "7", "8"}

var ServiceLabels = map[string]string{
	"1": "网站",
	"6": "APP",
	"7": "小程序",
	"8": "快应用",
}

// BizError mirrors icp.BizError: code != 200 in the MIIT envelope.
type BizError struct {
	Code int64
	Msg  string
}

func (e *BizError) Error() string {
	return fmt.Sprintf("icp biz error: code=%d msg=%s", e.Code, e.Msg)
}

// HTTPStatusError is returned when the HTTP status is not 200.
type HTTPStatusError struct {
	Status int
	URL    string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("unexpected http status %d for %s", e.Status, e.URL)
}

// Retryable reports whether an error is worth retrying (WAF 403/429/5xx, network errors).
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	switch e := err.(type) {
	case *HTTPStatusError:
		switch e.Status {
		case 403, 429, 500, 502, 503, 504:
			return true
		}
		return false
	case *BizError:
		return true
	}
	// network / io / json decode errors are treated as retryable
	return true
}

// Item is one record of params.list.
type Item struct {
	ServiceName      string `json:"serviceName"`
	Domain           string `json:"domain"`
	LeaderName       string `json:"leaderName"`
	NatureName       string `json:"natureName"`
	ServiceLicence   string `json:"serviceLicence"`
	UnitName         string `json:"unitName"`
	UpdateRecordTime string `json:"updateRecordTime"`
	DataID           int64  `json:"dataId"`
	// extra fields returned by the real API
	MainLicence string `json:"mainLicence,omitempty"`
	DomainID    int64  `json:"domainId,omitempty"`
	MainID      int64  `json:"mainId,omitempty"`
	ServiceID   int64  `json:"serviceId,omitempty"`
}

// PageResult is the parsed params object of queryByCondition.
type PageResult struct {
	PageNum  int64  `json:"pageNum"`
	PageSize int64  `json:"pageSize"`
	Total    int64  `json:"total"`
	Pages    int64  `json:"pages"`
	List     []Item `json:"list"`
}

// Row is the flattened export row used by CLI / Web UI.
type Row struct {
	Input            string `json:"input"`
	FullName         string `json:"full_name"`
	ServiceType      string `json:"service_type"`
	ServiceTypeLabel string `json:"service_type_label"`
	ServiceName      string `json:"service_name"`
	Domain           string `json:"domain"`
	ServiceLicence   string `json:"service_licence"`
	MainLicence      string `json:"main_licence,omitempty"`
	UnitName         string `json:"unit_name"`
	NatureName       string `json:"nature_name"`
	LeaderName       string `json:"leader_name"`
	UpdateRecordTime string `json:"update_record_time"`
	DataID           int64  `json:"data_id"`
}

// TaskError records a failed (unit, serviceType) task.
type TaskError struct {
	Input            string `json:"input"`
	FullName         string `json:"full_name"`
	ServiceType      string `json:"service_type"`
	ServiceTypeLabel string `json:"service_type_label"`
	Error            string `json:"error"`
}

// Challenge mirrors the real getCheckImagePoint params:
// {"smallImage","bigImage","uuid","height"}.
type Challenge struct {
	SmallImage string `json:"smallImage"`
	BigImage   string `json:"bigImage"`
	UUID       string `json:"uuid"`
	Height     int    `json:"height"`
}

// ProxyConfig describes an HTTP/HTTPS/SOCKS5 proxy:
// {enable, type, host, port, user, pass}. ToString produces
// "type://user:pass@host:port" or "type://host:port".
type ProxyConfig struct {
	Enable bool   `json:"enable"`
	Type   string `json:"type"` // http | https | socks5
	Host   string `json:"host"`
	Port   string `json:"port"`
	User   string `json:"user"`
	Pass   string `json:"pass"`
}

func (p ProxyConfig) ToString() string {
	if !p.Enable {
		return ""
	}
	host := strings.TrimSpace(p.Host)
	if host == "" {
		return ""
	}
	typ := strings.ToLower(strings.TrimSpace(p.Type))
	if typ == "" {
		typ = "http"
	}
	port := strings.TrimSpace(p.Port)
	u := url.URL{Scheme: typ}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else {
		u.Host = host
	}
	if p.User != "" {
		if p.Pass != "" {
			u.User = url.UserPassword(p.User, p.Pass)
		} else {
			u.User = url.User(p.User)
		}
	}
	return u.String()
}

// URLs allows overriding endpoints in tests.
type URLs struct {
	Auth  string
	Query string
	Info  string
	Point string
	Check string
}

func DefaultURLs() URLs {
	return URLs{Auth: AuthURL, Query: QueryURL, Info: InfoURL, Point: PointURL, Check: CheckURL}
}
