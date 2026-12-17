package export

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"strconv"
	"strings"

	"icpgo/internal/icp"
	"icpgo/internal/riskbird"
)

var (
	CompletionHeaders = []string{"原名称", "采用的全称", "候选数", "网站", "状态"}
	ICPHeaders        = []string{"原名称", "企业全称", "服务类型", "服务名称", "域名", "备案号",
		"主办单位性质", "负责人", "审核通过时间", "dataId"}
)

func completionRecord(r riskbird.CompletionRow) []string {
	status := r.Error
	if status == "" {
		if r.Chosen != "" {
			status = "已补全"
		} else {
			status = "无结果"
		}
	}
	return []string{r.Input, r.Chosen, strconv.Itoa(len(r.Candidates)), r.Website, status}
}

func icpRecord(r icp.Row) []string {
	return []string{
		r.Input, r.FullName, r.ServiceTypeLabel, r.ServiceName, r.Domain,
		r.ServiceLicence, r.NatureName, r.LeaderName, r.UpdateRecordTime, strconv.FormatInt(r.DataID, 10),
	}
}

func writeCSV(path string, headers []string, records [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// UTF-8 BOM so Excel opens Chinese correctly
	if _, err := f.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write(headers); err != nil {
		return err
	}
	for _, rec := range records {
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func ExportCompletionCSV(path string, rows []riskbird.CompletionRow) error {
	recs := make([][]string, 0, len(rows))
	for _, r := range rows {
		recs = append(recs, completionRecord(r))
	}
	return writeCSV(path, CompletionHeaders, recs)
}

func ExportICPCSV(path string, rows []icp.Row) error {
	recs := make([][]string, 0, len(rows))
	for _, r := range rows {
		recs = append(recs, icpRecord(r))
	}
	return writeCSV(path, ICPHeaders, recs)
}

func ExportJSON(path string, completion []riskbird.CompletionRow, icpRows []icp.Row) error {
	payload := struct {
		Completion []riskbird.CompletionRow `json:"completion"`
		ICP        []icp.Row                `json:"icp"`
	}{Completion: completion, ICP: icpRows}
	if payload.Completion == nil {
		payload.Completion = []riskbird.CompletionRow{}
	}
	if payload.ICP == nil {
		payload.ICP = []icp.Row{}
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0644)
}

// ---------------------------------------------------------------------------
// Minimal XLSX writer (stdlib only): two worksheets with inline strings.
// ---------------------------------------------------------------------------

type sheet struct {
	name    string
	headers []string
	records [][]string
	widths  []int
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func colName(idx int) string { // 0 -> A
	name := ""
	for idx >= 0 {
		name = string(rune('A'+idx%26)) + name
		idx = idx/26 - 1
	}
	return name
}

func buildSheetXML(s sheet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	b.WriteString(`<sheetData>`)
	rowIdx := 1
	writeRow := func(cells []string) {
		b.WriteString(fmt.Sprintf(`<row r="%d">`, rowIdx))
		for ci, val := range cells {
			ref := fmt.Sprintf("%s%d", colName(ci), rowIdx)
			b.WriteString(fmt.Sprintf(`<c r="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, xmlEscape(val)))
		}
		b.WriteString(`</row>`)
		rowIdx++
	}
	writeRow(s.headers)
	for _, rec := range s.records {
		writeRow(rec)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return b.String()
}

func ExportXLSX(path string, completion []riskbird.CompletionRow, icpRows []icp.Row) error {
	compRecs := make([][]string, 0, len(completion))
	for _, r := range completion {
		compRecs = append(compRecs, completionRecord(r))
	}
	icpRecs := make([][]string, 0, len(icpRows))
	for _, r := range icpRows {
		icpRecs = append(icpRecs, icpRecord(r))
	}
	sheets := []sheet{
		{name: "名称补全", headers: CompletionHeaders, records: compRecs},
		{name: "ICP备案结果", headers: ICPHeaders, records: icpRecs},
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	write := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
<Default Extension="xml" ContentType="application/xml"/>
<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
<Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`
	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	var wbSheets strings.Builder
	var wbRels strings.Builder
	for i, s := range sheets {
		wbSheets.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscape(s.name), i+1, i+1))
		wbRels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1))
	}
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets>` + wbSheets.String() + `</sheets></workbook>`
	wbRelsXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + wbRels.String() + `</Relationships>`

	if err := write("[Content_Types].xml", ct); err != nil {
		return err
	}
	if err := write("_rels/.rels", rels); err != nil {
		return err
	}
	if err := write("xl/workbook.xml", wb); err != nil {
		return err
	}
	if err := write("xl/_rels/workbook.xml.rels", wbRelsXML); err != nil {
		return err
	}
	for i, s := range sheets {
		if err := write(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), buildSheetXML(s)); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Close()
}
