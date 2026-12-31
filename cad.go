package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// CAD 管控表（單線、V0、V1）：每台機台的 BG／SG 各一列，是 P&ID 的工作來源
type PidCad struct {
	Eq     string  `json:"eq"`
	BS     string  `json:"bs"`
	Micap  string  `json:"micap"`
	Plant  string  `json:"plant"`
	Area   string  `json:"area"`
	Pts    float64 `json:"pts"`
	PtsTxt string  `json:"ptsTxt"` // 點數欄不是數字時的文字：拆機／改管／移機／改機／干涉／NA
	Drawer string  `json:"drawer"`
	Status string  `json:"status"` // 達成／進行中／尚未開始／擱置中／已取消／NA
	Note   string  `json:"note"`
	Visit  string  `json:"visit"`
	Due    string  `json:"due"`    // 預計繳交日＝會勘日 + 3 個工作天
	Layout string  `json:"layout"` // 排點完成日（空白＝沒有）；V＝有完成但沒日期
	Draw   string  `json:"draw"`   // 單線圖完成日
	V1     string  `json:"v1"`
	V2     string  `json:"v2"`
	Dis    bool    `json:"dis"` // 拆機
}

var (
	reAnyDate = regexp.MustCompile(`(\d{4})[/-](\d{1,2})[/-](\d{1,2})`)
	reNoteDay = regexp.MustCompile(`(\d{4})/(\d{1,2})/(\d{1,2})`)
	reLayoutK = regexp.MustCompile(`(預排|排點|改點|排、|排,|排，)[^，。；\n]{0,14}完成`)
	reDrawK   = regexp.MustCompile(`單線圖[^，。；\n]{0,6}完成`)
)

func lastDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if d := serialDate(raw); d != "" {
		return d
	}
	ms := reAnyDate.FindAllStringSubmatch(raw, -1)
	if len(ms) == 0 {
		if strings.EqualFold(raw, "V") {
			return "V"
		}
		return ""
	}
	m := ms[len(ms)-1]
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	return fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
}

// 備註裡「2026/12/08李明澤告知：改點、單線圖完成」這種句子：抓出排點完成、單線圖完成的日期
func noteDates(note string) (layout, draw string) {
	idx := reNoteDay.FindAllStringSubmatchIndex(note, -1)
	for i, m := range idx {
		end := len(note)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		seg := note[m[1]:end]
		y, _ := strconv.Atoi(note[m[2]:m[3]])
		mo, _ := strconv.Atoi(note[m[4]:m[5]])
		d, _ := strconv.Atoi(note[m[6]:m[7]])
		day := fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		if strings.Contains(seg, "未完成") {
			continue
		}
		dr := reDrawK.MatchString(seg)
		if reLayoutK.MatchString(seg) || dr && strings.Contains(seg, "排") {
			layout = day
		}
		if dr {
			draw = day
			if layout == "" {
				layout = day
			}
		}
	}
	return
}

func (p *Project) importCad(path string) (map[string]int, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	want := "后里"
	if mode == "銅鑼P2" {
		want = "銅鑼"
	}
	sheet := ""
	for _, s := range f.GetSheetList() {
		if strings.Contains(s, "單線") && strings.Contains(s, "V0") && strings.Contains(s, want) {
			sheet = s
		}
	}
	if sheet == "" {
		return nil, fmt.Errorf("這份 CAD 管控表裡找不到「%s」的單線、V0、V1 管控表工作表", want)
	}
	rows, err := f.GetRows(sheet, excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, err
	}
	hr := -1
	for i, r := range rows {
		if i > 12 {
			break
		}
		for _, c := range r {
			if strings.Contains(strings.ReplaceAll(c, " ", ""), "機台EQ") {
				hr = i
			}
		}
	}
	if hr < 0 {
		return nil, fmt.Errorf("CAD 管控表欄位對不到（機台EQ）")
	}
	col := func(name string, from int) int {
		for i := from; i < len(rows[hr]); i++ {
			if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(rows[hr][i], " ", ""), "\n", ""), name) {
				return i
			}
		}
		return -1
	}
	cV, cPl, cAr, cMic, cEq, cBS, cPt, cDr := col("會勘日期", 0), col("廠別", 0), col("Area", 0), col("Micap", 0), col("機台EQ", 0), col("BG/SG", 0), col("點數", 0), col("繪圖者", 0)
	cL, cM, cN, cO := col("BG排點", 0), col("BG完成日期(單線)", 0), col("SG排點", 0), col("SG完成日期(單線)", 0)
	cP, cQ, cR, cS := col("BG完成日期(V0)", 0), col("SG完成日期(V0)", 0), col("BG完成日期(V1)", 0), col("SG完成日期(V1)", 0)
	cT, cU := col("狀態", 0), col("備註", 0)
	if cEq < 0 || cBS < 0 || cT < 0 {
		return nil, fmt.Errorf("CAD 管控表欄位對不到（機台EQ／BG/SG／狀態）")
	}
	get := func(r []string, i int) string {
		if i >= 0 && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	hol := p.Config.holSet()
	out := map[string]*PidCad{}
	cnt := map[string]int{}
	for _, r := range rows[hr+1:] {
		eq := strings.ToUpper(get(r, cEq))
		bs := strings.ToUpper(get(r, cBS))
		if eq == "" || (bs != "BG" && bs != "SG") || strings.ContainsAny(eq, "/\n") {
			continue
		}
		c := &PidCad{Eq: eq, BS: bs, Micap: strings.TrimSuffix(get(r, cMic), ".0"), Plant: get(r, cPl), Area: get(r, cAr), Drawer: strings.ReplaceAll(get(r, cDr), "\n", "、"), Status: get(r, cT), Note: get(r, cU)}
		if c.Drawer == "NA" {
			c.Drawer = ""
		}
		if v, ok := fnum(get(r, cPt)); ok {
			c.Pts = v
		} else {
			c.PtsTxt = get(r, cPt)
		}
		c.Dis = c.PtsTxt == "拆機" || strings.Contains(c.Note, "拆機")
		c.Visit = lastDate(get(r, cV))
		if t, err := time.Parse(dfmt, c.Visit); err == nil {
			d := t
			for i := 0; i < 3; i++ {
				d = nextWork(d.AddDate(0, 0, 1), hol)
			}
			c.Due = d.Format(dfmt)
		}
		lay, dra, v1, v2 := cL, cM, cP, cR
		if bs == "SG" {
			lay, dra, v1, v2 = cN, cO, cQ, cS
		}
		c.Layout, c.Draw, c.V1, c.V2 = lastDate(get(r, lay)), lastDate(get(r, dra)), lastDate(get(r, v1)), lastDate(get(r, v2))
		nl, nd := noteDates(c.Note)
		if c.Layout == "" {
			c.Layout = nl
		}
		if c.Draw == "" {
			c.Draw = nd
		}
		if c.Draw != "" && c.Layout == "" {
			c.Layout = c.Draw
		}
		out[eq+"|"+bs] = c
		cnt[c.Status]++
	}
	p.PidCad = out
	p.pidSync(time.Now())
	cnt["rows"] = len(out)
	return cnt, nil
}
