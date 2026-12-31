package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

func colName(c int) string { n, _ := excelize.ColumnNumberToName(c); return n }

func cellStr(f *excelize.File, sh string, r, c int) string {
	a, _ := excelize.CoordinatesToCellName(c, r)
	v, _ := f.GetCellValue(sh, a)
	return strings.TrimSpace(v)
}

func cellDate(f *excelize.File, sh string, r, c int) string {
	a, _ := excelize.CoordinatesToCellName(c, r)
	v, _ := f.GetCellValue(sh, a, excelize.Options{RawCellValue: true})
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	var x float64
	if _, err := fmt.Sscanf(v, "%f", &x); err == nil && x > 20000 {
		t, err := excelize.ExcelDateToTime(x, false)
		if err == nil {
			return t.Format(dfmt)
		}
	}
	for _, l := range []string{"2006-01-02", "2006/01/02", "2006/1/2"} {
		if t, err := time.Parse(l, v); err == nil {
			return t.Format(dfmt)
		}
	}
	return ""
}

func cellFill(f *excelize.File, sh string, r, c int) string {
	a, _ := excelize.CoordinatesToCellName(c, r)
	id, err := f.GetCellStyle(sh, a)
	if err != nil || id == 0 {
		return ""
	}
	st, err := f.GetStyle(id)
	if err != nil || st == nil || len(st.Fill.Color) == 0 {
		return ""
	}
	col := strings.ToUpper(st.Fill.Color[0])
	if len(col) == 8 {
		col = col[2:]
	}
	return col
}

var rePerson = regexp.MustCompile(`^(.+?)（\d+\s*筆`)
var rePeriod = regexp.MustCompile(`^(\d{2})/(\d{2})~(\d{2})/(\d{2})$`)

func parsePeriod(s, due string) (string, string) {
	m := rePeriod.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", ""
	}
	dt, ok := pd(due)
	if !ok {
		return "", ""
	}
	var sm, sd, em, ed int
	fmt.Sscanf(m[1], "%d", &sm)
	fmt.Sscanf(m[2], "%d", &sd)
	fmt.Sscanf(m[3], "%d", &em)
	fmt.Sscanf(m[4], "%d", &ed)
	ey := dt.Year()
	sy := ey
	if sm > em {
		sy--
	}
	return time.Date(sy, time.Month(sm), sd, 0, 0, 0, 0, time.UTC).Format(dfmt),
		time.Date(ey, time.Month(em), ed, 0, 0, 0, 0, time.UTC).Format(dfmt)
}

// importXlsx reads a workbook: _meta (exact) or 個人排程 (parsed with heuristics).
func importXlsx(path string) (*Project, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if idx, _ := f.GetSheetIndex("_meta"); idx >= 0 {
		var sb strings.Builder
		for r := 1; r < 2000; r++ {
			v := cellStr(f, "_meta", r, 1)
			if v == "" {
				break
			}
			sb.WriteString(v)
		}
		var p Project
		if err := json.Unmarshal([]byte(sb.String()), &p); err == nil && p.Units != nil {
			return &p, nil
		}
	}
	sh := "個人排程"
	if i, _ := f.GetSheetIndex(sh); i < 0 {
		return nil, fmt.Errorf("找不到「個人排程」分頁，也沒有排程助手的專案資料（_meta）")
	}
	p := &Project{Config: defaultConfig(), Units: map[string]*Unit{}}
	rows, _ := f.GetRows(sh)
	sec := ""
	var blk *Block
	var cur *Unit
	type pinfo struct{ s, e string }
	actual := map[string]pinfo{}
	for r := 1; r <= len(rows); r++ {
		b := cellStr(f, sh, r, 2)
		eq := cellStr(f, sh, r, 5)
		bs := strings.ToUpper(cellStr(f, sh, r, 6))
		if b != "" && eq == "" {
			switch {
			case strings.HasPrefix(b, "A12（"):
				sec = "A12"
				blk = nil
			case strings.HasPrefix(b, "A3／A3M2（") || strings.HasPrefix(b, "A3（"):
				sec = "A3"
				blk = nil
			default:
				if m := rePerson.FindStringSubmatch(b); m != nil && sec != "" {
					blk = p.ensureBlock(sec, strings.TrimSpace(m[1]))
					cur = nil
				}
			}
			continue
		}
		if blk == nil || eq == "" || (bs != "BG" && bs != "SG") {
			continue
		}
		micap := cellStr(f, sh, r, 4)
		pts := 0.0
		fmt.Sscanf(cellStr(f, sh, r, 7), "%f", &pts)
		due := cellDate(f, sh, r, 2)
		note := cellStr(f, sh, r, 14)
		if cur != nil && cur.Eq == eq && cur.Micap == micap {
			cur.Rows = append(cur.Rows, Row{BS: bs, Pts: pts, Note: note, Done: cellDate(f, sh, r, 13)})
			continue
		}
		key := eq + "|" + micap
		for n := 2; p.Units[key] != nil; n++ {
			key = fmt.Sprintf("%s|%s#%d", eq, micap, n)
		}
		u := &Unit{Key: key, Eq: eq, Micap: micap, Loc: cellStr(f, sh, r, 12), Due0: due, ISO: ""}
		u.Rows = []Row{{BS: bs, Pts: pts, Note: note, Done: cellDate(f, sh, r, 13)}}
		if t, ok := pd(cellDate(f, sh, r, 9)); ok {
			u.Turn = t.AddDate(0, 0, -p.Config.TurnDays).Format(dfmt)
		}
		fill := cellFill(f, sh, r, 2)
		u.Yellow = fill == "FFF2CC"
		u.Grey = fill == "D9D9D9"
		u.Retreat = fill == "E4D7F5"
		s, e := parsePeriod(cellStr(f, sh, r, 8), due)
		actual[key] = pinfo{s, e}
		p.Units[key] = u
		blk.Order = append(blk.Order, key)
		cur = u
	}
	// derive pins so the engine reproduces the file's dates
	h := p.Config.holSet()
	for _, b := range p.Blocks {
		cursor := nextWork(p.blockStart(b), h)
		for _, k := range b.Order {
			u := p.Units[k]
			a := actual[k]
			as, ok1 := pd(a.s)
			ae, ok2 := pd(a.e)
			if !ok1 || !ok2 {
				continue
			}
			days := u.Days(&p.Config)
			s := nextWork(cursor, h)
			e := addWork(s, days, h)
			if !(s.Equal(as) && e.Equal(ae)) {
				if as.After(s) && addWork(as, days, h).Equal(ae) {
					u.MinStart = a.s
				} else {
					u.FixStart, u.FixEnd = a.s, a.e
				}
			}
			cursor = nextWork(ae.AddDate(0, 0, 1), h)
		}
	}
	// delivered machines from 機台清單
	for _, name := range f.GetSheetList() {
		if !strings.HasPrefix(name, "機台清單") {
			continue
		}
		rows, _ := f.GetRows(name)
		for r := 1; r <= len(rows); r++ {
			if cellStr(f, name, r, 2) != "已完成" {
				continue
			}
			eq := cellStr(f, name, r, 5)
			bs := strings.ToUpper(cellStr(f, name, r, 6))
			micap := cellStr(f, name, r, 4)
			if eq == "" {
				continue
			}
			pts := 0.0
			fmt.Sscanf(cellStr(f, name, r, 10), "%f", &pts)
			note := cellStr(f, name, r, 12)
			key := "DONE|" + eq + "|" + micap
			u := p.Units[key]
			if u == nil {
				sec := "A12"
				if strings.HasPrefix(cellStr(f, name, r, 9), "A3") {
					sec = "A3"
				}
				u = &Unit{Key: key, Eq: eq, Micap: micap, Loc: cellStr(f, name, r, 9), Delivered: true,
					Person: cellStr(f, name, r, 7), Sec: sec, DeliveredDate: cellDate(f, name, r, 11)}
				u.Retreat = cellFill(f, name, r, 2) != "" && cellFill(f, name, r, 3) == "E4D7F5"
				p.Units[key] = u
			}
			u.Rows = append(u.Rows, Row{BS: bs, Pts: pts, Note: note})
		}
	}
	return p, nil
}

// ---------------- export ----------------

type styler struct {
	f     *excelize.File
	cache map[string]int
}

func (s *styler) get(fill string, bold bool, color string, halign string, numfmt string, wrap bool, border bool, size float64) int {
	k := fmt.Sprintf("%s|%v|%s|%s|%s|%v|%v|%v", fill, bold, color, halign, numfmt, wrap, border, size)
	if id, ok := s.cache[k]; ok {
		return id
	}
	st := &excelize.Style{Font: &excelize.Font{Family: "微軟正黑體", Bold: bold, Color: color, Size: size}}
	if fill != "" {
		st.Fill = excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{fill}}
	}
	st.Alignment = &excelize.Alignment{Horizontal: halign, Vertical: "center", WrapText: wrap}
	if numfmt != "" {
		st.CustomNumFmt = &numfmt
	}
	if border {
		for _, side := range []string{"left", "right", "top", "bottom"} {
			st.Border = append(st.Border, excelize.Border{Type: side, Style: 1, Color: "BFC5CC"})
		}
	}
	id, _ := s.f.NewStyle(st)
	s.cache[k] = id
	return id
}

func xdate(s string) interface{} {
	if t, ok := pd(s); ok {
		return t
	}
	return ""
}

var wdName = []string{"日", "一", "二", "三", "四", "五", "六"}

func (p *Project) rowFill(u *Unit) string {
	switch {
	case u.Verify == "self":
		return "DDEBF7"
	case u.Verify == "gt":
		return "FCD5B4"
	case u.Grey:
		return "D9D9D9"
	case u.Retreat:
		return "E4D7F5"
	case u.Yellow:
		return "FFF2CC"
	case u.IsFSR(&p.Config):
		return "F8BBD0"
	case u.IsOld(&p.Config) || u.IsOldColor(&p.Config):
		return "C6EFCE"
	}
	return ""
}

func (p *Project) blockStats(b *Block) (n int, general, fsr, old float64) {
	for _, k := range b.Order {
		u := p.Units[k]
		if u == nil {
			continue
		}
		for _, r := range u.Rows {
			n++
			switch {
			case u.Retreat || u.IsOld(&p.Config): // 退圖：卡片仍顯示原本點數，但不算進該人員的繪製總點數
				old += r.Pts
			case u.IsFSR(&p.Config):
				fsr += r.Pts
			default:
				general += r.Pts
			}
		}
	}
	return
}

func num(x float64) string {
	if x == float64(int64(x)) {
		return fmt.Sprintf("%d", int64(x))
	}
	return fmt.Sprintf("%.1f", x)
}

const rulesText = "排程規則：「繪製期間」依主辦催繳日（Turn Over＋14 天）由早到晚排，尚無 Turn Over 者依預計繳交日接後；FSR（需求單，粉紅底）與舊機台（淡綠底；舊機台＋FSR 用粉紅底）排在一般機台之後；另有指定順序或日期者依指定；已繳交的機台移出後，其他機台日期不提前。工作天依點數區間表（BG／SG，同機台同日合計後進位），每人自排程起始日起連續排並扣除週末與國定假日；「預計繳交日」＝繪製期間的最後一天。區塊標題點數＝一般＋FSR（FSR 另列），舊機台與退圖機台不計點數（卡片仍顯示原本點數）。　淡黃底＝主辦催圖；職等考機台＝灰底；自主驗證＝淡藍底；總套驗證中＝淡橘底；淡紫底＝退圖。"

func noteWithLogs(u *Unit, i int, note string) string {
	if i != 0 || len(u.Logs) == 0 {
		return note
	}
	var ls []string
	for _, l := range u.Logs {
		ls = append(ls, l.Text)
	}
	if note != "" {
		return note + "；" + strings.Join(ls, "；")
	}
	return strings.Join(ls, "；")
}

func (p *Project) exportXlsx(path string) error {
	f := excelize.NewFile()
	defer f.Close()
	st := &styler{f: f, cache: map[string]int{}}
	sched := p.schedule()
	h := p.Config.holSet()
	_ = h

	sh := "個人排程"
	f.SetSheetName("Sheet1", sh)
	f.SetColWidth(sh, "A", "A", 2)
	widths := map[string]float64{"B": 13, "C": 6, "D": 12, "E": 22, "F": 8, "G": 7, "H": 14, "I": 13, "J": 7, "K": 8, "L": 9, "M": 14, "N": 56}
	for c, w := range widths {
		f.SetColWidth(sh, c, c, w)
	}
	f.SetColVisible(sh, "K:L", false)
	f.SetCellValue(sh, "B2", fmt.Sprintf("竣工圖個人排程（排程助手匯出 %s）", time.Now().Format("2006/01/02")))
	f.SetCellStyle(sh, "B2", "B2", st.get("", true, "1F2F5C", "left", "", false, false, 14))
	f.SetCellValue(sh, "B3", rulesText)
	f.MergeCell(sh, "B3", "N3")
	f.SetCellStyle(sh, "B3", "N3", st.get("", false, "444444", "left", "", true, false, 10))
	f.SetRowHeight(sh, 3, 78)

	r := 5
	secs := []struct{ id, label string }{{"A12", "A12"}, {"A3", "A3／A3M2"}}
	for _, sc := range secs {
		var blocks []*Block
		tn, tg, tf, to := 0, 0.0, 0.0, 0.0
		for _, b := range p.Blocks {
			if b.Sec == sc.id && b.Name != "" && len(b.Order) > 0 {
				blocks = append(blocks, b)
				n, g, fs, o := p.blockStats(b)
				tn += n
				tg += g
				tf += fs
				to += o
			}
		}
		if len(blocks) == 0 {
			continue
		}
		a := fmt.Sprintf("B%d", r)
		f.SetCellValue(sh, a, fmt.Sprintf("%s（%d 筆，共 %s 點＝一般 %s＋FSR %s｜舊機台 %s 點不計）", sc.label, tn, num(tg+tf), num(tg), num(tf), num(to)))
		f.SetCellStyle(sh, a, fmt.Sprintf("N%d", r), st.get("2F5597", true, "FFFFFF", "left", "", false, false, 12))
		r += 2
		for _, b := range blocks {
			n, g, fs, o := p.blockStats(b)
			f.SetCellValue(sh, fmt.Sprintf("B%d", r), fmt.Sprintf("%s（%d 筆，共 %s 點＝一般 %s＋FSR %s｜舊機台 %s 點不計）", b.Name, n, num(g+fs), num(g), num(fs), num(o)))
			f.SetCellStyle(sh, fmt.Sprintf("B%d", r), fmt.Sprintf("N%d", r), st.get("DDEBF7", true, "1F2F5C", "left", "", false, false, 11))
			r++
			heads := []string{"預計繳交日", "星期", "Micap", "機台EQ", "BG/SG", "點數", "繪製期間", "主辦催繳", "工作天", "狀態", "位置", "實際施工完成日", "備註"}
			for i, hd := range heads {
				c := fmt.Sprintf("%s%d", colName(2+i), r)
				f.SetCellValue(sh, c, hd)
				f.SetCellStyle(sh, c, c, st.get("D9E1F2", true, "1F2F5C", "center", "", false, true, 10))
			}
			r++
			for _, k := range b.Order {
				u := p.Units[k]
				if u == nil {
					continue
				}
				s := sched[k]
				ed, _ := pd(s.End)
				sd, _ := pd(s.Start)
				fill := p.rowFill(u)
				for i, rw := range u.Rows {
					put := func(col int, v interface{}, nf string, al string, wrap bool) {
						c := fmt.Sprintf("%s%d", colName(col), r)
						f.SetCellValue(sh, c, v)
						f.SetCellStyle(sh, c, c, st.get(fill, false, "000000", al, nf, wrap, true, 10))
					}
					put(2, xdate(s.End), "yyyy/mm/dd", "center", false)
					put(3, wdName[ed.Weekday()], "", "center", false)
					put(4, u.Micap, "", "center", false)
					put(5, u.Eq, "", "left", false)
					put(6, rw.BS, "", "center", false)
					put(7, rw.Pts, "", "center", false)
					put(8, fmt.Sprintf("%s~%s", sd.Format("01/02"), ed.Format("01/02")), "", "center", false)
					if s.Turn14 != "" {
						put(9, xdate(s.Turn14), "yyyy/mm/dd", "center", false)
					} else {
						put(9, "", "", "center", false)
					}
					put(10, s.Days, "", "center", false)
					put(11, "竣工中", "", "center", false)
					put(12, u.Loc, "", "center", false)
					put(13, xdate(rw.Done), "yyyy/mm/dd", "center", false)
					put(14, noteWithLogs(u, i, rw.Note), "", "left", true)
					_ = i
					r++
				}
			}
			r++
		}
		r++
	}
	f.SetPanes(sh, &excelize.Panes{Freeze: true, XSplit: 0, YSplit: 4, TopLeftCell: "A5", ActivePane: "bottomLeft"})

	// 每週完成清單（主辦催圖）
	wk := "每週完成清單"
	f.NewSheet(wk)
	for c, w := range map[string]float64{"A": 14, "B": 18, "C": 8, "D": 11, "E": 12, "F": 14, "G": 52} {
		f.SetColWidth(wk, c, c, w)
	}
	f.SetCellValue(wk, "A1", "主辦催圖　每週可完成清單（依預計繳交日分週）")
	f.SetCellStyle(wk, "A1", "A1", st.get("", true, "4A413A", "left", "", false, false, 14))
	for i, hd := range []string{"預計繳交日", "機台EQ", "BG/SG", "位置", "有無ISO圖", "Micap No.", "備註"} {
		c := fmt.Sprintf("%s2", colName(1+i))
		f.SetCellValue(wk, c, hd)
		f.SetCellStyle(wk, c, c, st.get("E4DFDA", true, "352208", "center", "", false, true, 10))
	}
	type wrow struct {
		due string
		u   *Unit
		r   Row
		i   int
	}
	var ws []wrow
	for _, b := range p.Blocks {
		for _, k := range b.Order {
			u := p.Units[k]
			if u != nil && u.Yellow {
				for i, rw := range u.Rows {
					ws = append(ws, wrow{sched[k].End, u, rw, i})
				}
			}
		}
	}
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].due < ws[j].due })
	row := 3
	var curWeek time.Time
	wi := -1
	for _, x := range ws {
		d, _ := pd(x.due)
		mon := d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
		if !mon.Equal(curWeek) {
			curWeek = mon
			wi++
			if wi > 0 {
				row++
			}
			cnt, pts := 0, 0.0
			for _, y := range ws {
				yd, _ := pd(y.due)
				ym := yd.AddDate(0, 0, -((int(yd.Weekday()) + 6) % 7))
				if ym.Equal(mon) {
					cnt++
					pts += y.r.Pts
				}
			}
			fill, fg := "8C8279", "FFFFFF"
			if wi%2 == 1 {
				fill, fg = "D6CFC7", "3A332D"
			}
			f.SetCellValue(wk, fmt.Sprintf("A%d", row), fmt.Sprintf("▍%s-%s　共 %d 台次／%s 點", mon.Format("01/02"), mon.AddDate(0, 0, 6).Format("01/02"), cnt, num(pts)))
			f.SetCellStyle(wk, fmt.Sprintf("A%d", row), fmt.Sprintf("G%d", row), st.get(fill, true, fg, "left", "", false, false, 11))
			row++
		}
		tint := "F1EEEA"
		if wi%2 == 1 {
			tint = "FFFFFF"
		}
		iso := "有"
		isoFill := tint
		if x.u.ISO == "無" {
			iso, isoFill = "無", "E8B79A"
		} else if x.u.ISO == "" {
			iso = "待確認"
		}
		vals := []interface{}{xdate(x.due), x.u.Eq, x.r.BS, x.u.Loc, iso, x.u.Micap, noteWithLogs(x.u, x.i, x.r.Note)}
		for i, v := range vals {
			c := fmt.Sprintf("%s%d", colName(1+i), row)
			f.SetCellValue(wk, c, v)
			fl := tint
			if (i == 1 || i == 4) && iso == "無" {
				fl = isoFill
			}
			nf := ""
			if i == 0 {
				nf = "yyyy/mm/dd"
			}
			al := "center"
			if i == 1 || i == 6 {
				al = "left"
			}
			f.SetCellStyle(wk, c, c, st.get(fl, i == 1 && iso == "無", "000000", al, nf, i == 6, true, 10))
		}
		row++
	}

	// 已完成清單
	dn := "已完成清單"
	f.NewSheet(dn)
	for c, w := range map[string]float64{"A": 22, "B": 8, "C": 7, "D": 10, "E": 10, "F": 14, "G": 12, "H": 60} {
		f.SetColWidth(dn, c, c, w)
	}
	for i, hd := range []string{"機台EQ", "BG/SG", "點數", "繪圖者", "位置", "交付日", "繳交總套", "備註"} {
		c := fmt.Sprintf("%s1", colName(1+i))
		f.SetCellValue(dn, c, hd)
		f.SetCellStyle(dn, c, c, st.get("FCD5B4", true, "5A2E14", "center", "", false, true, 10))
	}
	var dkeys []string
	for k, u := range p.Units {
		if u.Delivered {
			dkeys = append(dkeys, k)
		}
	}
	sort.Strings(dkeys)
	row = 2
	for _, k := range dkeys {
		u := p.Units[k]
		for _, rw := range u.Rows {
			vals := []interface{}{u.Eq, rw.BS, rw.Pts, u.Person, u.Loc, xdate(u.DeliveredDate), u.DeliveredTo, rw.Note}
			for i, v := range vals {
				c := fmt.Sprintf("%s%d", colName(1+i), row)
				f.SetCellValue(dn, c, v)
				nf := ""
				if i == 5 {
					nf = "yyyy/mm/dd"
				}
				f.SetCellStyle(dn, c, c, st.get("", false, "000000", "left", nf, i == 7, true, 10))
			}
			row++
		}
	}

	// _meta（排程助手可無損讀回）
	f.NewSheet("_meta")
	js, _ := json.Marshal(p)
	s := string(js)
	for i, r := 0, 1; i < len(s); r++ {
		j := i + 30000
		if j > len(s) {
			j = len(s)
		}
		for j < len(s) && !validCut(s, j) {
			j++
		}
		f.SetCellValue("_meta", fmt.Sprintf("A%d", r), s[i:j])
		i = j
	}
	f.SetSheetVisible("_meta", false)
	f.SetActiveSheet(0)
	return f.SaveAs(path)
}

func validCut(s string, i int) bool {
	// avoid cutting inside a UTF-8 sequence
	return i >= len(s) || (s[i]&0xC0) != 0x80
}
