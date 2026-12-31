package main

import (
	"fmt"
	"github.com/xuri/excelize/v2"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// P&ID 排程：每台機台的 B/G、S/G 各一筆工作（排點＋單線圖），要在 Move In 前 N 天完成

type PidBand struct {
	Min  float64 `json:"min"`
	Days int     `json:"days"`
}

type PidTask struct {
	Key      string  `json:"key"`
	Eq       string  `json:"eq"`
	Micap    string  `json:"micap"`
	BS       string  `json:"bs"`
	Loc      string  `json:"loc"`
	Sec      string  `json:"sec"`
	Pts      float64 `json:"pts"`
	MoveIn   string  `json:"moveIn"`
	Person   string  `json:"person"`
	Manual   bool    `json:"manual"`   // 舊版手動完成（相容）
	LayoutOK bool    `json:"layoutOk"` // 排點完成
	DrawOK   bool    `json:"drawOk"`   // 單線圖（V0 草圖）完成
	Ver      int     `json:"ver"`
	Job      string  `json:"job"` // v0＝第一次繪製；v0r＝V0 改圖；v1＝改圖轉 V1；v2＝轉 V2；空白＝沒有待辦（不在排程）
	Top      int     `json:"top"` // 重新進排程時的置頂順序（大的排前面）
	Dn0      bool    `json:"dn0"`
	Dn1      bool    `json:"dn1"`
	Dn2      bool    `json:"dn2"`
	Locked   bool    `json:"locked"` // 鎖定排程：重新匯入、自動分配都不會動它
	Dis      bool    `json:"dis"`    // 拆機：不派給 BG／SG，只給「拆機」人員
	Due      string  `json:"due"`    // CAD 管控表的預計繳交日（沒有 Move In 時當期限）
	Note     string  `json:"note"`
	Drawer   string  `json:"drawer"`
	Visit    string  `json:"visit"`
	PtsTxt   string  `json:"ptsTxt"`
	Single   string  `json:"single"`
	Cad0     string  `json:"cad0"`
	Cad1     string  `json:"cad1"`
}

// 派工進度表：每台機台的 P&ID 狀態
type PidDisp struct {
	Eq     string `json:"eq"`
	Gas    string `json:"gas"`
	MoveIn string `json:"moveIn"`
	Vendor string `json:"vendor"`
	Phk    string `json:"phk"`
	Kind   string `json:"kind"` // 需求單／新裝機
	Sec    string `json:"sec"`
	Loc    string `json:"loc"`
	St     string `json:"st"` // skip 不用畫（灰底）｜wip 施工中（黃底，已畫完 V0，可能改 V1）｜todo 待繪製 V0（無底色）｜v2 已完工機台 待轉 V2
}

const dispSheet = "派工一覽表"

func fillKind(f *excelize.File, sheet string, col, row int, cache map[int]string) string {
	cell, _ := excelize.CoordinatesToCellName(col, row)
	id, err := f.GetCellStyle(sheet, cell)
	if err != nil {
		return "none"
	}
	if v, ok := cache[id]; ok {
		return v
	}
	k := "none"
	if st, err := f.GetStyle(id); err == nil && st != nil && st.Fill.Type == "pattern" && st.Fill.Pattern == 1 && len(st.Fill.Color) > 0 {
		var r, g, b int
		hx := strings.TrimPrefix(st.Fill.Color[0], "#")
		if len(hx) > 6 {
			hx = hx[len(hx)-6:]
		}
		if _, e := fmt.Sscanf(hx, "%02x%02x%02x", &r, &g, &b); len(hx) == 6 && e == nil {
			mx, mn := math.Max(float64(r), math.Max(float64(g), float64(b))), math.Min(float64(r), math.Min(float64(g), float64(b)))
			switch {
			case mx-mn < 40 && mx >= 238: // 白或接近白
				k = "none"
			case mx-mn < 40:
				k = "grey"
			default:
				k = "yellow"
			}
		}
	}
	cache[id] = k
	return k
}

type dispResult struct{ Todo, Wip, Skip, V2, Tasks int }

func (p *Project) importDispatch(path string) (*dispResult, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := f.GetRows(dispSheet, excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, fmt.Errorf("這不是派工進度表（找不到工作表「%s」）", dispSheet)
	}
	col := func(rs [][]string, name string) int {
		for _, r := range rs {
			for i, c := range r {
				if strings.Contains(strings.ReplaceAll(c, " ", ""), name) {
					return i
				}
			}
		}
		return -1
	}
	head := rows
	if len(head) > 3 {
		head = head[:3]
	}
	cN, cG, cM, cV := col(head, "機台名稱"), col(head, "氣體別"), col(head, "Movein"), col(head, "派圖")
	if cN < 0 || cG < 0 {
		return nil, fmt.Errorf("派工一覽表欄位對不到（機台名稱／氣體別）")
	}
	cK := col(head, "工程類別")
	cLoc, cFl, cP := col(head, "位置"), col(head, "樓層"), col(head, "PHK日期")
	get := func(r []string, i int) string {
		if i >= 0 && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	disp := map[string]*PidDisp{}
	res := &dispResult{}
	cache := map[int]string{}
	for i, r := range rows {
		eq := strings.ToUpper(get(r, cN))
		if i < 2 || eq == "" || eq == "機台名稱" {
			continue
		}
		st := "todo"
		switch fillKind(f, dispSheet, cN+1, i+1, cache) {
		case "grey":
			st = "skip"
			res.Skip++
		case "yellow":
			st = "wip"
			res.Wip++
		default:
			res.Todo++
		}
		mi := serialDate(get(r, cM))
		if mi == "" {
			if t, err := time.Parse("2006/1/2", get(r, cM)); err == nil {
				mi = t.Format(dfmt)
			}
		}
		ph := serialDate(get(r, cP))
		pos := strings.ToUpper(get(r, cLoc))
		sec := "A3"
		if strings.HasPrefix(pos, "A1") || strings.HasPrefix(pos, "A2") {
			sec = "A12"
		}
		disp[eq] = &PidDisp{Kind: get(r, cK), Sec: sec, Eq: eq, Gas: strings.ToUpper(get(r, cG)), MoveIn: mi, Phk: ph, Vendor: get(r, cV), Loc: get(r, cLoc) + "-" + cleanNum(get(r, cFl)), St: st}
	}
	if rows2, err := f.GetRows("已完工機台", excelize.Options{RawCellValue: true}); err == nil { // 切到已完工機台：待轉 V2
		h2 := rows2
		if len(h2) > 2 {
			h2 = h2[:2]
		}
		n2, g2, k2, l2, m2 := col(h2, "機台名稱"), col(h2, "氣體別"), col(h2, "工程類別"), col(h2, "位置"), col(h2, "Movein")
		for i, r := range rows2 {
			eq := strings.ToUpper(get(r, n2))
			if i == 0 || eq == "" || eq == "機台名稱" || disp[eq] != nil {
				continue
			}
			sec2 := "A3"
			if ps := strings.ToUpper(get(r, l2)); strings.HasPrefix(ps, "A1") || strings.HasPrefix(ps, "A2") {
				sec2 = "A12"
			}
			disp[eq] = &PidDisp{Kind: get(r, k2), Sec: sec2, Eq: eq, Gas: strings.ToUpper(get(r, g2)), MoveIn: serialDate(get(r, m2)), St: "v2"}
			res.V2++
		}
	}
	p.PidDisp = disp
	p.pidSync(time.Now())
	n := 0
	for _, t := range p.Pid {
		if !t.done() {
			n++
		}
	}
	res.Tasks = n
	return res, nil
}

// 人員類別 kind（空白＝都可以／BG／SG／拆機）能不能接這筆工作：拆機的工作只給拆機人員，BG／SG 人員不接
// 這個人能不能畫這筆：類別（BG／SG／拆機）和畫圖範圍（A1A2／A3）都要符合
func (p *Project) pidPersonOK(name string, t *PidTask) bool {
	if !pidKindOK(p.PidKind[name], t) {
		return false
	}
	if sc := p.PidScope[name]; sc != "" && !t.Dis && pidZoneSec(t.Eq, t.Sec) != sc {
		return false
	}
	return true
}

func (p *Project) pidScopeTxt(name string) string {
	switch p.PidScope[name] {
	case "A12":
		return "（A1A2）"
	case "A3":
		return "（A3／A3M2）"
	}
	return ""
}

func pidKindOK(kind string, t *PidTask) bool {
	if kind == "" {
		return true
	}
	if t.Dis {
		return kind == "拆機"
	}
	switch kind {
	case "BG-A1A2":
		return t.BS == "BG" && pidZoneSec(t.Eq, t.Sec) == "A12"
	case "BG-A3":
		return t.BS == "BG" && pidZoneSec(t.Eq, t.Sec) == "A3"
	}
	return kind == t.BS
}

// 依機台碼第 6 碼判斷區域：1–6＝A1A2，L／M／P／Q＝A3（含 A3M2）；其他用管控表的區域
func pidZoneSec(eq, fallback string) string {
	r := []rune(eq)
	if len(r) >= 6 {
		switch r[5] {
		case '1', '2', '3', '4', '5', '6':
			return "A12"
		case 'L', 'M', 'P', 'Q':
			return "A3"
		}
	}
	return fallback
}

func (c *Config) pidBands() []PidBand {
	if len(c.PidBands) == 0 {
		return []PidBand{{51, 14}, {26, 11}, {16, 8}, {10, 5}, {5, 3}, {1, 1}}
	}
	b := append([]PidBand(nil), c.PidBands...)
	sort.Slice(b, func(i, j int) bool { return b[i].Min > b[j].Min })
	return b
}

func (c *Config) pidLead(pts float64) int {
	for _, b := range c.pidBands() {
		if pts >= b.Min {
			return b.Days
		}
	}
	return 1
}

func (t *PidTask) stepsDone() bool { return t.Manual || t.Single == "V" || (t.LayoutOK && t.DrawOK) }
func (t *PidTask) done() bool {
	switch t.Job {
	case "":
		return true
	case "v0":
		return t.stepsDone()
	}
	return false
}

// 一台機台的 BG 或 SG 目前 V0／V1／V2 各完成了沒
func (p *Project) pidLevels(eq, bs string) (bool, bool, bool, string) {
	if t := p.Pid[eq+"|"+bs]; t != nil && t.Ver >= 2 {
		v0 := t.Dn0
		if t.Job == "v0" {
			v0 = t.stepsDone()
		}
		return v0, t.Dn1, t.Dn2, t.Job
	}
	if c := p.PidCad[eq+"|"+bs]; c != nil {
		return c.Status == "達成" || c.Draw != "", c.V1 != "", c.V2 != "", ""
	}
	if d := p.PidDisp[eq]; d != nil {
		switch d.St {
		case "wip":
			return true, false, false, ""
		case "v2":
			return true, true, false, ""
		}
	}
	return false, false, false, ""
}

func (p *Project) pidEnsure(eq, bs string) *PidTask {
	key := eq + "|" + bs
	if t := p.Pid[key]; t != nil {
		return t
	}
	r, ok := p.Ctl[eq]
	d := p.PidDisp[eq]
	pts := r.BG
	if bs == "SG" {
		pts = r.SG
	}
	if v, has := p.PidPts[key]; has {
		pts = v
	}
	t := &PidTask{Key: key, Eq: eq, BS: bs, Micap: r.Micap, Loc: r.Loc, Sec: r.Sec, Pts: pts, MoveIn: r.MoveIn, Single: r.Single, Cad0: r.Cad0, Cad1: r.Cad1, Ver: 2}
	if d != nil {
		if d.MoveIn != "" {
			t.MoveIn = d.MoveIn
		}
		if !ok {
			t.Loc, t.Sec = d.Loc, d.Sec
		}
		switch d.St {
		case "wip":
			t.Dn0 = true
		case "v2":
			t.Dn0, t.Dn1 = true, true
		}
	}
	if p.Pid == nil {
		p.Pid = map[string]*PidTask{}
	}
	p.Pid[key] = t
	return t
}

// 匯入管控表／派工進度表後：同步 P&ID 工作。
// 有派工進度表：只有「待繪製 V0」（無底色）的機台要排；沒有就用管控表（單線圖還沒完成、Move In 在 30 天前以內）
// 工程管控表上這台、這個系統有點數：我們家一定有做（以管控表為主，不管 CAD 表寫已取消或備註切給別家）
func (p *Project) ctlOurs(eq, bs string) bool {
	r, ok := p.Ctl[eq]
	if !ok {
		return false
	}
	if bs == "SG" {
		return r.SG > 0
	}
	return r.BG > 0
}

func (p *Project) pidIsRemoved(eq string) bool {
	for _, x := range p.PidRemoved {
		if x == eq {
			return true
		}
	}
	return false
}

func (p *Project) pidSync(now time.Time) {
	p.pidSync0(now)
	for k, t := range p.Pid { // 刪除的機台不再出現
		if p.pidIsRemoved(t.Eq) {
			delete(p.Pid, k)
		}
	}
}

func (p *Project) pidSync0(now time.Time) {
	if p.Pid == nil {
		p.Pid = map[string]*PidTask{}
	}
	cut := now.AddDate(0, 0, -30).Format(dfmt)
	keep := map[string]bool{}
	up := func(eq, bs string, pts float64, mi string, r CtlRow, hasCtl bool) {
		key := eq + "|" + bs
		keep[key] = true
		if o := p.Pid[key]; o != nil && o.Locked {
			return
		}
		t := p.Pid[key]
		if t == nil {
			t = &PidTask{Key: key, Eq: eq, BS: bs}
			p.Pid[key] = t
		}
		if t.Ver < 2 {
			t.Ver, t.Job = 2, "v0"
		}
		if v := p.PidMoveIn[eq]; v != "" {
			mi = v
		}
		t.Micap, t.Loc, t.Sec, t.Pts, t.MoveIn = r.Micap, r.Loc, r.Sec, pts, mi
		t.Single, t.Cad0, t.Cad1 = r.Single, r.Cad0, r.Cad1
		_ = hasCtl
	}
	if len(p.PidCad) > 0 {
		for _, c := range p.PidCad {
			if c.Status == "已取消" && (p.PidBack[c.Eq+"|"+c.BS] || p.ctlOurs(c.Eq, c.BS)) { // 確認是我們家做的：當成尚未開始
				c.Status = "尚未開始"
			}
			if c.Status != "尚未開始" && c.Status != "進行中" {
				continue
			}
			if c.Layout != "" && c.Draw != "" { // 排點和單線圖都完成了：不用排
				continue
			}
			r, hasCtl := p.Ctl[c.Eq]
			if !hasCtl {
				r = CtlRow{Eq: c.Eq, Micap: c.Micap}
			}
			mi := r.MoveIn
			phk := ""
			if d := p.PidDisp[c.Eq]; d != nil {
				if mi == "" {
					mi = d.MoveIn
				}
				phk = d.Phk
				if r.Loc == "" {
					r.Loc, r.Sec = d.Loc, d.Sec
				}
			}
			_ = phk
			if r.Sec == "" {
				r.Sec = "A3"
				if strings.HasPrefix(strings.ToUpper(c.Plant), "A1") || strings.HasPrefix(strings.ToUpper(c.Plant), "A2") {
					r.Sec = "A12"
				}
			}
			if r.Loc == "" {
				r.Loc = c.Plant + "-" + c.Area
			}
			pts := c.Pts
			if pts == 0 {
				pts = map[string]float64{"BG": r.BG, "SG": r.SG}[c.BS]
			}
			if v, has := p.PidPts[c.Eq+"|"+c.BS]; has {
				pts = v
			}
			up(c.Eq, c.BS, pts, mi, r, hasCtl)
			t := p.Pid[c.Eq+"|"+c.BS]
			t.Dis, t.Due, t.Note, t.Drawer, t.Visit, t.PtsTxt = c.Dis, c.Due, c.Note, c.Drawer, c.Visit, c.PtsTxt
			if c.Layout != "" {
				t.LayoutOK = true
			}
			if c.Draw != "" {
				t.DrawOK = true
			}
		}
	} else if len(p.PidDisp) > 0 {
		for eq, d := range p.PidDisp {
			if d.St != "todo" {
				continue
			}
			r, ok := p.Ctl[eq]
			mi := d.MoveIn
			if mi == "" {
				mi = r.MoveIn
			}
			if !ok {
				r = CtlRow{Eq: eq, Loc: d.Loc}
			}
			for _, bs := range []string{"BG", "SG"} {
				if !strings.Contains(d.Gas, bs) {
					continue
				}
				pts := r.BG
				if bs == "SG" {
					pts = r.SG
				}
				if v, has := p.PidPts[eq+"|"+bs]; has {
					pts = v
				} else if ok && pts <= 0 {
					continue
				}
				up(eq, bs, pts, mi, r, ok)
			}
		}
	} else {
		for eq, r := range p.Ctl {
			for _, bs := range []string{"BG", "SG"} {
				pts := r.BG
				if bs == "SG" {
					pts = r.SG
				}
				if v, has := p.PidPts[eq+"|"+bs]; has {
					pts = v
				}
				key := eq + "|" + bs
				if p.Pid[key] == nil && (pts <= 0 || r.MoveIn == "" || r.MoveIn < cut || r.Single == "V" || r.Single == "NA") {
					continue
				}
				up(eq, bs, pts, r.MoveIn, r, true)
			}
		}
		return
	}
	for k, t := range p.Pid { // 派工進度表已不是「待繪製」的，第一次繪製的工作移除（改圖／轉版的不動）
		if !keep[k] && t.Job == "v0" && !t.Locked {
			delete(p.Pid, k)
		}
	}
}

type PidTaskView struct {
	*PidTask
	Done     bool   `json:"done"`
	Vendor   string `json:"vendor"`
	Phk      string `json:"phk"`
	Kind     string `json:"kind"`
	Deadline string `json:"deadline"`
	Lead     int    `json:"lead"`
	Start    string `json:"start"`
	End      string `json:"end"`
	Urgent   bool   `json:"urgent"`
}

type PidPerson struct {
	Scope string        `json:"scope"`
	Name  string        `json:"name"`
	Stop  bool          `json:"stop"`
	Kind  string        `json:"kind"`
	Tasks []PidTaskView `json:"tasks"`
}

type PidFlag struct {
	Back   bool    `json:"back"` // 已確認是我們家做的（不是切給別家）
	Task   bool    `json:"task"` // 排程裡有這筆工作
	Person string  `json:"person"`
	Layout bool    `json:"layout"`
	V0     bool    `json:"v0"`
	V1     bool    `json:"v1"`
	V2     bool    `json:"v2"`
	Job    string  `json:"job"`
	Exists bool    `json:"exists"` // CAD 管控表有這一列
	Stat   string  `json:"stat"`
	Note   string  `json:"note"`
	Drawer string  `json:"drawer"`
	Dis    bool    `json:"dis"`
	PtsTxt string  `json:"ptsTxt"`
	CPts   float64 `json:"cpts"`
	LD     string  `json:"ld"`
	DD     string  `json:"dd"`
}

type PidStatus struct {
	Eq     string   `json:"eq"`
	Micap  string   `json:"micap"`
	Loc    string   `json:"loc"`
	Sec    string   `json:"sec"`
	BG     float64  `json:"bg"`
	SG     float64  `json:"sg"`
	MoveIn string   `json:"moveIn"`
	Single string   `json:"single"`
	Cad0   string   `json:"cad0"`
	Cad1   string   `json:"cad1"`
	St     string   `json:"st"` // 派工進度表狀態：skip／wip／todo／v2（空＝沒在派工表）
	Vendor string   `json:"vendor"`
	Phk    string   `json:"phk"`
	Person string   `json:"person"`
	PBG    string   `json:"pbg"`
	PSG    string   `json:"psg"`
	Gas    string   `json:"gas"`
	Kind   string   `json:"kind"`
	BGT    *PidFlag `json:"bgt"`
	SGT    *PidFlag `json:"sgt"`
	Done   bool     `json:"done"` // P&ID 都完成了（單線圖 V／NA，或這台所有工作手動完成）
}

func dlKey(s string) string {
	if s == "" {
		return "9999-12-31"
	}
	return s
}

func (p *Project) pidDeadline(t *PidTask) string {
	d, err := time.Parse(dfmt, t.MoveIn)
	if err != nil {
		return t.Due
	}
	return d.AddDate(0, 0, -p.Config.pidLead(t.Pts)).Format(dfmt)
}

func (p *Project) pidMigrate() {
	for _, t := range p.Pid {
		if t.Ver < 2 {
			t.Ver, t.Job = 2, "v0"
		}
	}
}

func (p *Project) pidView(now time.Time) map[string]interface{} {
	p.pidMigrate()
	hol := p.Config.holSet()
	today := now.Format(dfmt)
	per := p.Config.PidDays
	if per < 1 {
		per = 1
	}
	var all []*PidTask
	for _, t := range p.Pid {
		all = append(all, t)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Top != all[j].Top {
			return all[i].Top > all[j].Top
		}
		a, b := dlKey(p.pidDeadline(all[i])), dlKey(p.pidDeadline(all[j]))
		if a != b {
			return a < b
		}
		return all[i].Key < all[j].Key
	})
	mk := func(t *PidTask) PidTaskView {
		vd, ph, kd := "", "", ""
		if d := p.PidDisp[t.Eq]; d != nil {
			vd, ph, kd = d.Vendor, d.Phk, d.Kind
		}
		return PidTaskView{PidTask: t, Vendor: vd, Phk: ph, Kind: kd, Done: t.done(), Deadline: p.pidDeadline(t), Lead: p.Config.pidLead(t.Pts)}
	}
	people := []PidPerson{}
	idx := map[string]int{}
	for _, n := range p.PidPeople {
		idx[n] = len(people)
		people = append(people, PidPerson{Name: n, Scope: p.PidScope[n], Stop: p.PidStop[n], Kind: p.PidKind[n], Tasks: []PidTaskView{}})
	}
	cur := map[string]time.Time{}
	pool := []PidTaskView{}
	list := []PidTaskView{}
	urgent := 0
	for _, t := range all {
		v := mk(t)
		if !v.Done {
			if i, ok := idx[t.Person]; ok && t.Person != "" {
				c, ok2 := cur[t.Person]
				if !ok2 {
					c = now
				}
				st := nextWork(c, hol)
				en := addWork(st, per, hol)
				v.Start, v.End = st.Format(dfmt), en.Format(dfmt)
				cur[t.Person] = en.AddDate(0, 0, 1)
				v.Urgent = t.Job == "v0" && v.Deadline != "" && v.End > v.Deadline
				people[i].Tasks = append(people[i].Tasks, v)
			} else {
				v.Urgent = t.Job == "v0" && v.Deadline != "" && v.Deadline <= today
				pool = append(pool, v)
			}
			if v.Urgent {
				urgent++
			}
		}
		list = append(list, v)
	}
	// 清單視圖：BG／SG 分開（未完成依期限排序）
	st := []PidStatus{}
	byEq := map[string][]*PidTask{}
	for _, t := range p.Pid {
		byEq[t.Eq] = append(byEq[t.Eq], t)
	}
	for _, r := range p.Ctl {
		d := r.Single == "V" || r.Single == "NA"
		if ts := byEq[r.Eq]; len(ts) > 0 {
			d = true
			for _, t := range ts {
				if !t.done() {
					d = false
				}
			}
		}
		pb, ps := "", ""
		var fb, fs *PidFlag
		_, _ = fb, fs
		for _, t := range byEq[r.Eq] {
			if t.BS == "BG" {
				pb = t.Person
			} else {
				ps = t.Person
			}
		}
		st = append(st, PidStatus{BGT: fb, SGT: fs, PBG: pb, PSG: ps, Eq: r.Eq, Micap: r.Micap, Loc: r.Loc, Sec: r.Sec, BG: r.BG, SG: r.SG, MoveIn: r.MoveIn, Single: r.Single, Cad0: r.Cad0, Cad1: r.Cad1, Done: d})
	}
	v2from := p.Config.PidV2From
	if v2from == "" {
		v2from = "2026-12-01"
	}
	for eq, d := range p.PidDisp {
		if d.St == "v2" && d.MoveIn < v2from { // 待轉 V2 只顯示 12 月以後的機台
			continue
		}
		if _, ok := p.Ctl[eq]; ok {
			continue
		}
		st = append(st, PidStatus{Eq: eq, Loc: d.Loc, Sec: d.Sec, MoveIn: d.MoveIn})
	}
	{
		seen := map[string]bool{}
		for _, x := range st {
			seen[x.Eq] = true
		}
		for _, c := range p.PidCad {
			if seen[c.Eq] {
				continue
			}
			seen[c.Eq] = true
			sec := "A3"
			if a := strings.ToUpper(c.Plant); strings.HasPrefix(a, "A1") || strings.HasPrefix(a, "A2") {
				sec = "A12"
			}
			st = append(st, PidStatus{Eq: c.Eq, Micap: c.Micap, Loc: c.Plant + "-" + c.Area, Sec: sec, MoveIn: c.Visit})
		}
	}
	{ // 管控表裡有、但派工表是「待轉 V2」且太早的，也不顯示
		keepSt := st[:0]
		for _, x := range st {
			if p.pidIsRemoved(x.Eq) {
				continue
			}
			if d := p.PidDisp[x.Eq]; d != nil && d.St == "v2" && d.MoveIn < v2from && p.Pid[x.Eq+"|BG"] == nil && p.Pid[x.Eq+"|SG"] == nil {
				continue
			}
			keepSt = append(keepSt, x)
		}
		st = keepSt
	}
	for i := range st {
		for _, bs := range []string{"BG", "SG"} {
			v0, v1, v2, job := p.pidLevels(st[i].Eq, bs)
			f := &PidFlag{V0: v0, V1: v1, V2: v2, Job: job, Layout: v0}
			if t := p.Pid[st[i].Eq+"|"+bs]; t != nil {
				f.Person, f.Layout = t.Person, t.LayoutOK || t.Single == "V" || v0
				f.Task = true
			}
			if c := p.PidCad[st[i].Eq+"|"+bs]; c != nil {
				f.Back = p.PidBack[c.Eq+"|"+c.BS] || p.ctlOurs(c.Eq, c.BS)
				f.Exists, f.Stat, f.Note, f.Drawer, f.Dis, f.PtsTxt, f.CPts, f.LD, f.DD = true, c.Status, c.Note, c.Drawer, c.Dis, c.PtsTxt, c.Pts, c.Layout, c.Draw
				f.Layout = f.Layout || c.Layout != ""
			}
			if w := p.PidDrawer[st[i].Eq+"|"+bs]; w != "" {
				f.Person = w
			}
			if bs == "BG" {
				st[i].BGT = f
			} else {
				st[i].SGT = f
			}
		}
		if v, ok := p.PidPts[st[i].Eq+"|BG"]; ok {
			st[i].BG = v
		}
		if v, ok := p.PidPts[st[i].Eq+"|SG"]; ok {
			st[i].SG = v
		}
		if d := p.PidDisp[st[i].Eq]; d != nil {
			st[i].St, st[i].Vendor, st[i].Phk, st[i].Kind, st[i].Gas = d.St, d.Vendor, d.Phk, d.Kind, d.Gas
			if v := p.PidMoveIn[st[i].Eq]; v != "" {
				st[i].MoveIn = v
			}
			if st[i].Sec == "" {
				st[i].Sec = d.Sec
			}
			if st[i].Loc == "" || st[i].Loc == "-" {
				st[i].Loc = d.Loc
			}
			if st[i].MoveIn == "" {
				st[i].MoveIn = d.MoveIn
			}
			st[i].Done = d.St != "todo"
		}
	}
	sort.Slice(st, func(i, j int) bool {
		if st[i].MoveIn != st[j].MoveIn {
			return st[i].MoveIn > st[j].MoveIn
		}
		return st[i].Eq < st[j].Eq
	})
	bands := p.Config.pidBands()
	return map[string]interface{}{"people": people, "pool": pool, "list": list, "status": st, "hasCad": len(p.PidCad) > 0, "urgent": urgent, "bands": bands, "per": per, "removed": append([]string{}, p.PidRemoved...)}
}

func pidOp(o op) error {
	proj.pidMigrate()
	if proj.Pid == nil {
		proj.Pid = map[string]*PidTask{}
	}
	switch o.Op {
	case "pidAssign":
		t := proj.Pid[o.Key]
		if t == nil {
			return fmt.Errorf("找不到這筆工作")
		}
		if t.Locked {
			return fmt.Errorf("這筆已鎖定，請先解除鎖定")
		}
		if o.Name != "" {
			ok := false
			for _, n := range proj.PidPeople {
				ok = ok || n == o.Name
			}
			if !ok {
				return fmt.Errorf("找不到這個人")
			}
			if !proj.pidPersonOK(o.Name, t) {
				k := proj.PidKind[o.Name] + proj.pidScopeTxt(o.Name)
				w := t.BS
				if t.Dis {
					w = "拆機"
				}
				return fmt.Errorf("%s 是 %s 人員，不能分配 %s 的工作", o.Name, k, w)
			}
		}
		t.Person = o.Name
	case "pidDrawer": // 狀態頁選繪製者：Key＝機台碼|BG／SG、Name＝人名（空白＝清除）
		if o.Name != "" {
			ok := false
			for _, n := range proj.PidPeople {
				ok = ok || n == o.Name
			}
			if !ok {
				return fmt.Errorf("找不到這個人")
			}
		}
		if t := proj.Pid[o.Key]; t != nil && !t.done() {
			if o.Name != "" {
				if !proj.pidPersonOK(o.Name, t) {
					return fmt.Errorf("%s 的類別或畫圖範圍不符，不能分配這筆工作", o.Name)
				}
			}
			t.Person = o.Name
		}
		if proj.PidDrawer == nil {
			proj.PidDrawer = map[string]string{}
		}
		if o.Name == "" {
			delete(proj.PidDrawer, o.Key)
		} else {
			proj.PidDrawer[o.Key] = o.Name
		}
	case "pidLock": // Key＝工作、Text＝on／off
		if t := proj.Pid[o.Key]; t != nil {
			t.Locked = o.Text == "on"
		}
	case "pidLockCol": // Name＝人員、Text＝on／off：鎖住（或解開）他所有未完成的工作
		for _, t := range proj.Pid {
			if t.Person == o.Name && o.Name != "" && !t.done() {
				t.Locked = o.Text == "on"
			}
		}
	case "pidStop": // Name＝人員、Text＝on／off：停止他的排程（自動分配不會再給他、不會動他現有的）
		if proj.PidStop == nil {
			proj.PidStop = map[string]bool{}
		}
		if o.Text == "on" {
			proj.PidStop[o.Name] = true
		} else {
			delete(proj.PidStop, o.Name)
		}
	case "pidRemove": // Key＝機台碼（或 機台碼|BG）：切給別家，整台從 P&ID 刪除
		eq, _, _ := strings.Cut(o.Key, "|")
		if eq == "" {
			return fmt.Errorf("找不到機台")
		}
		if !proj.pidIsRemoved(eq) {
			proj.PidRemoved = append(proj.PidRemoved, eq)
		}
		for k, t := range proj.Pid {
			if t.Eq == eq {
				delete(proj.Pid, k)
			}
		}
	case "pidRestore": // Name＝機台碼：把刪除的機台加回來
		n := proj.PidRemoved[:0]
		for _, x := range proj.PidRemoved {
			if x != o.Name {
				n = append(n, x)
			}
		}
		proj.PidRemoved = n
		proj.pidSync(time.Now())
	case "pidBack": // Key＝機台碼|BG／SG：確認還是我們家做的，從「切給別家」清單拿掉、回到 P&ID
		if proj.PidBack == nil {
			proj.PidBack = map[string]bool{}
		}
		proj.PidBack[o.Key] = o.Text != "off"
		eq, _, _ := strings.Cut(o.Key, "|")
		n := proj.PidRemoved[:0]
		for _, x := range proj.PidRemoved {
			if x != eq {
				n = append(n, x)
			}
		}
		proj.PidRemoved = n
		proj.pidSync(time.Now())
	case "pidMoveYear": // Key＝機台碼（可多台用逗號分隔）、Text＝年份：把 Move In 的年份改掉（來源表年份打錯時用），重新匯入也沿用
		yr, err := strconv.Atoi(o.Text)
		if err != nil || yr < 2000 || yr > 2100 {
			return fmt.Errorf("年份不正確")
		}
		if proj.PidMoveIn == nil {
			proj.PidMoveIn = map[string]string{}
		}
		for _, eq := range strings.Split(o.Key, ",") {
			eq = strings.TrimSpace(eq)
			cur := ""
			for _, t := range proj.Pid {
				if t.Eq == eq && t.MoveIn != "" {
					cur = t.MoveIn
				}
			}
			if d, e := time.Parse(dfmt, cur); e == nil {
				nv := time.Date(yr, d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Format(dfmt)
				proj.PidMoveIn[eq] = nv
				for _, t := range proj.Pid {
					if t.Eq == eq {
						t.MoveIn = nv
					}
				}
			}
		}
		proj.pidSync(time.Now())
	case "pdfDir": // Name＝吋表 PDF 資料夾
		proj.Config.PdfDir = strings.TrimSpace(strings.Trim(strings.TrimSpace(o.Name), `"`))
	case "pidPts": // 手動改點數：Key＝機台碼、Name＝BG／SG、Text＝點數（空白＝改回管控表的值）
		if o.Name != "BG" && o.Name != "SG" {
			return fmt.Errorf("請指定 BG 或 SG")
		}
		k := o.Key + "|" + o.Name
		if proj.PidPts == nil {
			proj.PidPts = map[string]float64{}
		}
		if strings.TrimSpace(o.Text) == "" {
			delete(proj.PidPts, k)
		} else {
			v, err := strconv.ParseFloat(strings.TrimSpace(o.Text), 64)
			if err != nil || v < 0 {
				return fmt.Errorf("點數請輸入數字")
			}
			proj.PidPts[k] = v
		}
		proj.pidSync(time.Now())
	case "pidStep": // 排點／單線圖完成：Type＝layout／draw，Text＝on／off
		t := proj.Pid[o.Key]
		if t == nil {
			return fmt.Errorf("找不到這筆工作")
		}
		on := o.Text != "off"
		if o.Type == "layout" {
			t.LayoutOK = on
		} else {
			t.DrawOK = on
		}
		if !on {
			t.Manual = false
		}
	case "pidJob": // 狀態頁按鈕：v0r（V0 改圖）／v1（改圖轉 V1）／v2（轉 V2）→ 字卡回到排程最上面
		if o.Type != "v0r" && o.Type != "v1" && o.Type != "v2" {
			return fmt.Errorf("不認得的動作")
		}
		eq, bs, _ := strings.Cut(o.Key, "|")
		t := proj.pidEnsure(eq, bs)
		if t.Job == "v0" && t.stepsDone() {
			t.Dn0 = true
		}
		if t.Job == "v0" {
			t.LayoutOK, t.DrawOK, t.Manual = false, false, false
		}
		if o.Type == "v0r" {
			t.Dn0 = false
		}
		t.Job = o.Type
		proj.PidTopSeq++
		t.Top = proj.PidTopSeq
	case "pidJobDone": // 改圖／轉版的字卡按完成：從排程刪除，回到狀態頁打勾
		t := proj.Pid[o.Key]
		if t == nil || t.Job == "" || t.Job == "v0" {
			return fmt.Errorf("這筆沒有待完成的改圖／轉版")
		}
		switch t.Job {
		case "v0r":
			t.Dn0 = true
		case "v1":
			t.Dn0, t.Dn1 = true, true
		case "v2":
			t.Dn0, t.Dn1, t.Dn2 = true, true, true
		}
		t.Job, t.Top = "", 0
	case "pidDone":
		t := proj.Pid[o.Key]
		if t == nil {
			return fmt.Errorf("找不到這筆工作")
		}
		t.Manual = o.Text != "off"
	case "pidAddPerson":
		n := strings.TrimSpace(o.Name)
		if n == "" {
			return fmt.Errorf("請輸入人名")
		}
		for _, x := range proj.PidPeople {
			if x == n {
				return fmt.Errorf("已經有這個人")
			}
		}
		proj.PidPeople = append(proj.PidPeople, n)
		if proj.PidKind == nil {
			proj.PidKind = map[string]string{}
		}
		proj.PidKind[n] = o.Type
	case "pidSetKind": // 改人員負責 BG／SG（空白＝都可以）；已分配但不符的工作回到未分配
		if o.Type != "" && o.Type != "BG" && o.Type != "BG-A1A2" && o.Type != "BG-A3" && o.Type != "SG" && o.Type != "拆機" {
			return fmt.Errorf("類別只能是 BG、BG-A1A2、BG-A3、SG 或 拆機")
		}
		if proj.PidKind == nil {
			proj.PidKind = map[string]string{}
		}
		proj.PidKind[o.Name] = o.Type
		for _, t := range proj.Pid {
			if t.Person == o.Name && !proj.pidPersonOK(o.Name, t) {
				t.Person = ""
			}
		}
	case "pidSetScope": // Name＝人員、Type＝A12／A3／空白（全部）；已分配但超出範圍的工作回到未分配
		if o.Type != "" && o.Type != "A12" && o.Type != "A3" {
			return fmt.Errorf("範圍只能是 A1A2、A3 或 全部")
		}
		if proj.PidScope == nil {
			proj.PidScope = map[string]string{}
		}
		if o.Type == "" {
			delete(proj.PidScope, o.Name)
		} else {
			proj.PidScope[o.Name] = o.Type
		}
		for _, t := range proj.Pid {
			if t.Person == o.Name && !t.Locked && !proj.pidPersonOK(o.Name, t) {
				t.Person = ""
			}
		}
	case "pidDelPerson":
		var np []string
		for _, x := range proj.PidPeople {
			if x != o.Name {
				np = append(np, x)
			}
		}
		proj.PidPeople = np
		delete(proj.PidKind, o.Name)
		delete(proj.PidScope, o.Name)
		for _, t := range proj.Pid {
			if t.Person == o.Name {
				t.Person = ""
			}
		}
	case "pidAuto": // 未分配的工作，依期限先後，逐筆給「最早做完」的人
		if len(proj.PidPeople) == 0 {
			return fmt.Errorf("請先新增 P&ID 人員")
		}
		now := time.Now()
		hol := proj.Config.holSet()
		per := proj.Config.PidDays
		if per < 1 {
			per = 1
		}
		cur := map[string]time.Time{}
		for _, n := range proj.PidPeople {
			cur[n] = now
		}
		var ts []*PidTask
		for _, t := range proj.Pid {
			if t.done() {
				continue
			}
			if t.Person != "" {
				if c, ok := cur[t.Person]; ok {
					_ = c
				}
			}
			ts = append(ts, t)
		}
		sort.Slice(ts, func(i, j int) bool {
			a, b := dlKey(proj.pidDeadline(ts[i])), dlKey(proj.pidDeadline(ts[j]))
			if a != b {
				return a < b
			}
			return ts[i].Key < ts[j].Key
		})
		for _, t := range ts { // 已分配的先占位
			if c, ok := cur[t.Person]; ok && t.Person != "" {
				cur[t.Person] = addWork(nextWork(c, hol), per, hol).AddDate(0, 0, 1)
			}
		}
		for _, t := range ts {
			if t.Person != "" {
				continue
			}
			best := ""
			for _, n := range proj.PidPeople {
				if proj.PidStop[n] || !proj.pidPersonOK(n, t) {
					continue
				}
				if best == "" || cur[n].Before(cur[best]) {
					best = n
				}
			}
			if best == "" {
				continue
			}
			t.Person = best
			cur[best] = addWork(nextWork(cur[best], hol), per, hol).AddDate(0, 0, 1)
		}
	}
	return nil
}

func cleanNum(s string) string {
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.FormatFloat(f, 'g', 10, 64)
	}
	return s
}
