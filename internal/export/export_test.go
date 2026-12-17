package export

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icpgo/internal/icp"
	"icpgo/internal/riskbird"
)

func TestExports(t *testing.T) {
	dir := t.TempDir()
	comp := []riskbird.CompletionRow{{
		Input:      "腾讯",
		Candidates: []riskbird.Candidate{{Name: "腾讯有限公司", Website: "https://x.example.com"}},
		Chosen:     "腾讯有限公司",
		Website:    "https://x.example.com",
	}}
	rows := []icp.Row{{
		Input: "腾讯", FullName: "腾讯有限公司", ServiceType: "1", ServiceTypeLabel: "网站",
		ServiceName: "腾讯网", Domain: "qq.com", ServiceLicence: "粤B2-1",
		UnitName: "腾讯有限公司", NatureName: "企业", LeaderName: "张三",
		UpdateRecordTime: "2024-01-01", DataID: 1001,
	}}

	cpath := filepath.Join(dir, "comp.csv")
	ipath := filepath.Join(dir, "icp.csv")
	jpath := filepath.Join(dir, "all.json")
	xpath := filepath.Join(dir, "all.xlsx")
	if err := ExportCompletionCSV(cpath, comp); err != nil {
		t.Fatal(err)
	}
	if err := ExportICPCSV(ipath, rows); err != nil {
		t.Fatal(err)
	}
	if err := ExportJSON(jpath, comp, rows); err != nil {
		t.Fatal(err)
	}
	if err := ExportXLSX(xpath, comp, rows); err != nil {
		t.Fatal(err)
	}

	b, _ := os.ReadFile(ipath)
	if !strings.HasPrefix(string(b), "\xEF\xBB\xBF") || !strings.Contains(string(b), "粤B2-1") || !strings.Contains(string(b), "腾讯网") {
		t.Fatalf("bad icp csv: %q", string(b))
	}
	cb, _ := os.ReadFile(cpath)
	if !strings.Contains(string(cb), "腾讯有限公司") || !strings.Contains(string(cb), "已补全") {
		t.Fatalf("bad completion csv: %s", string(cb))
	}
	var data struct {
		Completion []map[string]interface{} `json:"completion"`
		ICP        []map[string]interface{} `json:"icp"`
	}
	jb, _ := os.ReadFile(jpath)
	if err := json.Unmarshal(jb, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Completion) != 1 || len(data.ICP) != 1 || data.ICP[0]["domain"] != "qq.com" {
		t.Fatalf("bad json: %s", string(jb))
	}
	st, err := os.Stat(xpath)
	if err != nil || st.Size() < 500 {
		t.Fatalf("xlsx missing/small: %v size=%v", err, st)
	}
}
