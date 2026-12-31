package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

const ctlSheet = "美光HOOK UP (裝機)"
const fsrSheet = "美光FSR"

// 工程管控表 → 未分配。回傳 (新增台數, 其中完工, 其中未完工, 更新進度台數)
type ctlResult struct {
	Added, Done, Wip, Updated, Skipped, TurnUpd, Resorted, Dolls, Purged, NotOurs int
}

func serialDate(s string) string {
	s = strings.TrimSpace(s)
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 30000 && f < 80000 {
		t := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(f))
		return t.Format("2006-01-02")
	}
	if len(s) >= 10 {
		if _, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return s[:10]
		}
	}
	return ""
}

func fnum(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil
}

func hdr(rows [][]string, want string, from int) int {
	for _, r := range rows {
		for i := from; i < len(r); i++ {
			if strings.Contains(strings.ReplaceAll(r[i], " ", ""), want) {
				return i
			}
		}
	}
	return -1
}

// 美光FSR 工作表：機台碼 → Turn Over（HOOK-UP B/G 的會勘日；空白或NA時取 PRE HOOK UP 的會勘日）
// 機台碼儲存格有刪除線＝不是我們家的機台
func isStruck(f *excelize.File, sheet string, col, row int, cache map[int]bool) bool {
	cell, err := excelize.CoordinatesToCellName(col+1, row)
	if err != nil {
		return false
	}
	id, err := f.GetCellStyle(sheet, cell)
	if err != nil {
		return false
	}
	if v, ok := cache[id]; ok {
		return v
	}
	st, err := f.GetStyle(id)
	v := err == nil && st != nil && st.Font != nil && st.Font.Strike
	cache[id] = v
	return v
}

func fsrTurns(f *excelize.File, struck map[string]bool) map[string]string {
	out := map[string]string{}
	sc := map[int]bool{}
	found := false
	for _, n := range f.GetSheetList() {
		if n == fsrSheet {
			found = true
		}
	}
	if !found {
		return out
	}
	it, err := f.Rows(fsrSheet)
	if err != nil {
		return out
	}
	defer it.Close()
	cEQ := -1
	var cDates []int
	ri := 0
	for it.Next() {
		ri++
		r, _ := it.Columns(excelize.Options{RawCellValue: true})
		if cEQ < 0 {
			if ri > 8 {
				break
			}
			for i, c := range r {
				c = strings.ReplaceAll(strings.ReplaceAll(c, " ", ""), "\n", "")
				if c == "EQID" {
					cEQ = i
				}
			}
			if cEQ >= 0 {
				for i, c := range r {
					if strings.Contains(strings.ReplaceAll(c, " ", ""), "會勘日") {
						cDates = append(cDates, i)
					}
				}
			}
			continue
		}
		if cEQ >= len(r) || len(cDates) == 0 {
			continue
		}
		eq := strings.TrimSpace(r[cEQ])
		if eq == "" || eq == "NA" {
			continue
		}
		if isStruck(f, fsrSheet, cEQ, ri, sc) {
			struck[strings.TrimSpace(eq)] = true
			continue
		}
		d := ""
		if len(cDates) > 1 && cDates[1] < len(r) {
			d = serialDate(r[cDates[1]])
		}
		if d == "" && cDates[0] < len(r) {
			d = serialDate(r[cDates[0]])
		}
		if d != "" {
			if _, dup := out[eq]; !dup {
				out[eq] = d
			}
		}
	}
	return out
}

func (p *Project) importCtl(path, cutoff string) (*ctlResult, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	found := false
	for _, s := range f.GetSheetList() {
		if s == ctlSheet {
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("這不是工程管控表（找不到工作表「%s」）", ctlSheet)
	}
	it, err := f.Rows(ctlSheet)
	if err != nil {
		return nil, err
	}
	defer it.Close()
	var all [][]string
	empty := 0
	for it.Next() {
		r, _ := it.Columns(excelize.Options{RawCellValue: true})
		all = append(all, r)
		if len(all) > 5 {
			if len(r) > 9 && strings.TrimSpace(r[9]) != "" {
				empty = 0
			} else {
				empty++
			}
			if empty > 60 {
				break
			}
		}
		if len(all) > 6000 {
			break
		}
	}
	head := all
	if len(head) > 5 {
		head = head[:5]
	}
	cEQ := hdr(head, "EQID", 0)
	cMic := hdr(head, "MiCAP", 0)
	cTurn := hdr(head, "TURNOVER", 0)
	if cEQ < 0 || cMic < 0 || cTurn < 0 {
		return nil, fmt.Errorf("管控表欄位對不到（EQ ID／MiCAP_NO／TURN OVER）")
	}
	cPlant, cFloor := 1, 2
	cPipe, cTest := cTurn+5, cTurn+6 // 主機台：配管進度、測試進度
	// 其他群組（B/G、S/G、PUMP）的配管／測試欄：每組 7 欄，從主機台後 8 欄起，主機台 8 欄寬
	grp := [][2]int{{cTurn + 12, cTurn + 13}, {cTurn + 19, cTurn + 20}, {cTurn + 26, cTurn + 27}}
	var cNote []int
	for i, c := range head[1] {
		if strings.Contains(strings.ReplaceAll(c, " ", ""), "備註") {
			cNote = append(cNote, i)
		}
	}
	cSingle, cCad0, cCad1, cMove := hdr(head, "單線圖", 0), hdr(head, "CAD-V0", 0), hdr(head, "CAD-V1", 0), hdr(head, "MoveIn", 0)
	if cSingle < 0 || cCad0 < 0 || cCad1 < 0 || cMove < 0 {
		cSingle, cCad0, cCad1, cMove = 4, 5, 6, 19
	}
	cBG := hdr(head, "B/G", 56)
	cSG := hdr(head, "S/G", 56)
	if cBG < 0 || cSG < 0 {
		cBG, cSG = 58, 59
	}
	// Turn Over 是 NA 時，用這列其他日期欄（會勘日、預完日期、實際完工日期、Move In、TURN ON）裡最晚的一天判斷是不是舊機台
	var cDates []int
	for i, c := range head[3] {
		c = strings.ReplaceAll(strings.ReplaceAll(c, " ", ""), "\n", "")
		if strings.Contains(c, "會勘日") || strings.Contains(c, "預完日期") || strings.Contains(c, "實際完工日期") || strings.Contains(c, "MoveIn") || strings.Contains(c, "TURNON") {
			cDates = append(cDates, i)
		}
	}
	get := func(r []string, i int) string {
		if i >= 0 && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	byEq := map[string]*Unit{}
	for _, u := range p.Units {
		if _, ok := byEq[u.Eq]; !ok {
			byEq[u.Eq] = u
		}
	}
	struck := map[string]bool{}
	fsrT := fsrTurns(f, struck)
	latest := func(r []string) string {
		m := ""
		for _, c := range cDates {
			if c < len(r) {
				if d := serialDate(r[c]); d > m {
					m = d
				}
			}
		}
		return m
	}
	res := &ctlResult{}
	p.Ctl = map[string]CtlRow{}
	removedEq := map[string]bool{}
	for _, x := range proj.Removed {
		removedEq[x] = true
	}
	stc := map[int]bool{}
	for ri := 4; ri < len(all); ri++ { // 裝機工作表：機台碼有刪除線的
		if e := get(all[ri], cEQ); e != "" && e != "EQ ID" && isStruck(f, ctlSheet, cEQ, ri+1, stc) {
			struck[e] = true
		}
	}
	for k, u := range p.Units { // 不是我們家的機台：已在排程、還沒交付的也移除
		if !u.Delivered && struck[strings.TrimSpace(u.Eq)] {
			for _, b := range p.Blocks {
				var no []string
				for _, x := range b.Order {
					if x != k {
						no = append(no, x)
					}
				}
				b.Order = no
			}
			delete(p.Units, k)
			res.NotOurs++
		}
	}
	changed := map[*Block]bool{}
	pickTurn := func(u *Unit, ctlT string) string {
		ft := fsrT[u.Eq]
		if u.IsFSR(&p.Config) {
			if ft != "" {
				return ft
			}
			return ctlT
		}
		if ctlT != "" {
			return ctlT
		}
		return ft
	}
	// 娃娃機（SN2PL 開頭）不用畫圖：不匯入，已在排程裡（還沒交付）的也移除
	for k, u := range p.Units {
		if !u.Delivered && isDollEq(u.Eq) {
			for _, b := range p.Blocks {
				var no []string
				for _, x := range b.Order {
					if x != k {
						no = append(no, x)
					}
				}
				b.Order = no
			}
			delete(p.Units, k)
			res.Dolls++
		}
	}
	for ri := 4; ri < len(all); ri++ {
		r := all[ri]
		eq := get(r, cEQ)
		if eq == "" || eq == "EQ ID" {
			continue
		}
		if struck[eq] || removedEq[eq] {
			continue
		}
		if isDollEq(eq) {
			if byEq[eq] == nil {
				if bg, _ := fnum(get(r, cBG)); bg > 0 {
					res.Dolls++
				} else if sg, _ := fnum(get(r, cSG)); sg > 0 {
					res.Dolls++
				}
			}
			continue
		}
		var notes []string
		for _, c := range cNote {
			if n := get(r, c); n != "" {
				dup := false
				for _, x := range notes {
					if x == n {
						dup = true
					}
				}
				if !dup {
					notes = append(notes, n)
				}
			}
		}
		note := strings.Join(notes, "；")
		note = strings.NewReplacer("\r", "", "\n", " ").Replace(note)
		pp, ok1 := fnum(get(r, cPipe))
		tp, ok2 := fnum(get(r, cTest))
		done, have := false, ok1 && ok2
		if ok1 && ok2 {
			done = pp >= 0.9999 && tp >= 0.9999
		} else { // 主機台沒有進度（NA）：看其他有進度的群組是否都 100%
			n, all100 := 0, true
			for _, g := range grp {
				a, okA := fnum(get(r, g[0]))
				b, okB := fnum(get(r, g[1]))
				if okA && okB {
					n++
					if a < 0.9999 || b < 0.9999 {
						all100 = false
					}
					if a < pp || n == 1 {
						pp, tp = a, b
					}
				}
			}
			done = n > 0 && all100
			have = n > 0
		}
		if !have { // 管控表沒有進度資料（NA）：記成 -1，畫面顯示「無進度資料」
			pp, tp = -1, -1
		}
		{ // 記下管控表這一列（新增機台時可自動帶入）
			cb, _ := fnum(get(r, cBG))
			cs, _ := fnum(get(r, cSG))
			ct := serialDate(get(r, cTurn))
			ct = pickTurn(&Unit{Eq: eq}, ct)
			cplant := get(r, cPlant)
			csec := "A3"
			if strings.HasPrefix(cplant, "A1") || strings.HasPrefix(cplant, "A2") {
				csec = "A12"
			}
			csec = pidZoneSec(eq, csec) // 以機台碼第 6 碼為準
			p.Ctl[eq] = CtlRow{Eq: eq, Micap: get(r, cMic), Loc: strings.ReplaceAll(cplant, "-", "") + "-" + get(r, cFloor), Turn: ct, BG: cb, SG: cs, Note: note, Sec: csec, Pipe: pp, Test: tp, Done: done, MoveIn: serialDate(get(r, cMove)), Single: strings.ToUpper(get(r, cSingle)), Cad0: strings.ToUpper(get(r, cCad0)), Cad1: strings.ToUpper(get(r, cCad1))}
		}
		if u := byEq[eq]; u != nil && cutoff != "" && u.Turn == "" && !u.Delivered { // 未分配、沒有 Turn Over 的舊機台：依其他日期判斷，太舊就移出
			if b := p.blockOf(u.Key); b != nil && b.Name == "" {
				if d := latest(r); d != "" && d < cutoff {
					var no []string
					for _, x := range b.Order {
						if x != u.Key {
							no = append(no, x)
						}
					}
					b.Order = no
					delete(p.Units, u.Key)
					delete(byEq, eq)
					res.Purged++
					continue
				}
			}
		}
		if u := byEq[eq]; u != nil { // 排程裡已有：順序不動，只依機台碼更新 Turn Over；若還在未分配且鎖定，更新進度
			if t := pickTurn(u, serialDate(get(r, cTurn))); t != "" && t != u.Turn && !u.Delivered {
				u.Turn = t
				res.TurnUpd++
				if b := p.blockOf(u.Key); b != nil && b.Name != "" {
					changed[b] = true
				}
			}
			if u.Prog == "wip" && p.blockOf(u.Key) != nil { // 未分配或已預排的未完工機台：更新進度，完工就解鎖
				u.PipeP, u.TestP = pp, tp
				if done {
					u.Prog = "done"
					res.Updated++
				}
			}
			continue
		}
		bg, _ := fnum(get(r, cBG))
		sg, _ := fnum(get(r, cSG))
		if bg <= 0 && sg <= 0 {
			res.Skipped++
			continue
		}
		if strings.Contains(note, "取消施作") {
			res.Skipped++
			continue
		}
		turn := serialDate(get(r, cTurn))
		if turn != "" && cutoff != "" && turn < cutoff {
			res.Skipped++
			continue
		}
		if turn == "" && cutoff != "" {
			if d := latest(r); d != "" && d < cutoff { // 沒有 Turn Over，其他日期也都早於起日
				res.Skipped++
				continue
			}
		}
		plant := get(r, cPlant)
		sec := "A3"
		if strings.HasPrefix(plant, "A1") || strings.HasPrefix(plant, "A2") {
			sec = "A12"
		}
		sec = pidZoneSec(eq, sec) // 以機台碼第 6 碼為準
		loc := strings.ReplaceAll(plant, "-", "") + "-" + get(r, cFloor)
		u := &Unit{Eq: eq, Micap: get(r, cMic), Loc: loc, Turn: turn, Prog: "wip", PipeP: pp, TestP: tp}
		if t := pickTurn(u, turn); t != "" {
			u.Turn = t
		}
		if done {
			u.Prog = "done"
		}
		if bg > 0 {
			u.Rows = append(u.Rows, Row{BS: "BG", Pts: bg, Note: note})
		}
		if sg > 0 {
			u.Rows = append(u.Rows, Row{BS: "SG", Pts: sg, Note: note})
		}
		key := eq + "|" + u.Micap
		for i := 2; p.Units[key] != nil; i++ {
			key = fmt.Sprintf("%s|%s#%d", eq, u.Micap, i)
		}
		u.Key = key
		p.Units[key] = u
		byEq[eq] = u
		b := p.ensureBlock(sec, "")
		b.Order = append(b.Order, key)
		res.Added++
		if done {
			res.Done++
		} else {
			res.Wip++
		}
	}
	p.fixPoolZones()
	p.pidSync(time.Now())
	for b := range changed { // Turn Over 變動的人員，依規則重新排序（鎖定的不動）
		autoSort(p, b)
		res.Resorted++
	}
	return res, nil
}

// ---- 已完成清單：從備註抓交付日與繳交總套 ----
var (
	reOrig  = regexp.MustCompile(`原預計繳交日\s*\S+`)
	reFull  = regexp.MustCompile(`^\s*(\d{4})[/-](\d{1,2})[/-](\d{1,2})`)
	reShort = regexp.MustCompile(`^\s*(\d{1,2})/(\d{1,2})`)
)

func noteDate(text string, now time.Time) string {
	text = reOrig.ReplaceAllString(text, "")
	best := ""
	for _, seg := range regexp.MustCompile(`[；;\n]`).Split(text, -1) {
		d := ""
		if m := reFull.FindStringSubmatch(seg); m != nil {
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			dd, _ := strconv.Atoi(m[3])
			d = fmt.Sprintf("%04d-%02d-%02d", y, mo, dd)
		} else if m := reShort.FindStringSubmatch(seg); m != nil {
			mo, _ := strconv.Atoi(m[1])
			dd, _ := strconv.Atoi(m[2])
			if mo >= 1 && mo <= 12 && dd >= 1 && dd <= 31 {
				y := now.Year()
				if t := time.Date(y, time.Month(mo), dd, 0, 0, 0, 0, time.UTC); t.After(now.AddDate(0, 0, 1)) {
					y--
				}
				d = fmt.Sprintf("%04d-%02d-%02d", y, mo, dd)
			}
		}
		if d > best {
			best = d
		}
	}
	return best
}

func noteTo(text string) string {
	a, b := strings.LastIndex(text, "帆宣"), strings.LastIndex(text, "銳澤")
	switch {
	case a < 0 && b < 0:
		return ""
	case a > b:
		return "帆宣"
	}
	return "銳澤"
}

type doneView struct {
	*Unit
	ShowDate string `json:"showDate"`
	ShowTo   string `json:"showTo"`
}

func (p *Project) doneViews(now time.Time) []doneView {
	out := []doneView{}
	limit := now.AddDate(0, -2, 0).Format("2006-01-02")
	for _, u := range p.Units {
		if !u.Delivered {
			continue
		}
		var parts []string
		seen := map[string]bool{}
		for _, r := range u.Rows {
			if r.Note != "" && !seen[r.Note] {
				seen[r.Note] = true
				parts = append(parts, r.Note)
			}
		}
		for _, l := range u.Logs {
			parts = append(parts, l.Text)
		}
		txt := strings.Join(parts, "；")
		d, to := noteDate(txt, now), noteTo(txt)
		if u.GtAt != "" || d == "" { // 走過程式流程、或備註沒有日期：用按下「已交付」填的日期
			if u.DeliveredDate != "" {
				d = u.DeliveredDate
			}
		}
		if to == "" || u.GtAt != "" {
			if u.DeliveredTo != "" {
				to = u.DeliveredTo
			}
		}
		if d != "" && d < limit {
			continue
		}
		out = append(out, doneView{Unit: u, ShowDate: d, ShowTo: to})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ShowDate != out[j].ShowDate {
			return out[i].ShowDate > out[j].ShowDate
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// 總套驗證中滿 5 天 → 自動移到已完成
func (p *Project) autoFinish(now time.Time) bool {
	ch := false
	for _, u := range p.Units {
		if u.Delivered || u.Verify != "gt" || u.GtAt == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", u.GtAt)
		if err != nil || now.Before(t.AddDate(0, 0, 5)) {
			continue
		}
		if b := p.blockOf(u.Key); b != nil {
			p.finishUnit(u, b)
			ch = true
		}
	}
	return ch
}

// 移出排程，同一個人其他機台日期不提前
func (p *Project) finishUnit(u *Unit, b *Block) {
	sc := p.schedule()
	for _, k := range b.Order {
		if k == u.Key {
			continue
		}
		x := p.Units[k]
		if x == nil || x.FixStart != "" {
			continue
		}
		if x.MinStart == "" || x.MinStart < sc[k].Start {
			x.MinStart = sc[k].Start
		}
	}
	u.Delivered, u.Person, u.Sec = true, b.Name, b.Sec
	p.removeFromBlocks(u.Key)
}

// 不排程的機台碼：SN2PL 開頭是娃娃機，不用畫圖
func isDollEq(eq string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(eq)), "SN2PL")
}

// fixPoolZones 區域放錯的機台（依機台碼第 6 碼）移到正確區域的未分配（支援中的人除外）
func (p *Project) fixPoolZones() {
	type mv struct {
		from    *Block
		key, to string
	}
	var list []mv
	for _, b := range p.Blocks {
		if b.Home != "" { // 支援中的人，在別的區域是刻意的
			continue
		}
		for _, k := range b.Order {
			u := p.Units[k]
			if u == nil {
				continue
			}
			if z := pidZoneSec(u.Eq, b.Sec); z != b.Sec {
				list = append(list, mv{b, k, z})
			}
		}
	}
	for _, m := range list {
		var no []string
		for _, x := range m.from.Order {
			if x != m.key {
				no = append(no, x)
			}
		}
		m.from.Order = no
		nb := p.ensureBlock(m.to, "")
		nb.Order = append(nb.Order, m.key)
	}
}
