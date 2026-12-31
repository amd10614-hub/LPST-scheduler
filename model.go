package main

import (
	"math"
	"regexp"
	"strings"
	"time"
)

type Band struct {
	Min float64 `json:"min"`
	BG  float64 `json:"bg"`
	SG  float64 `json:"sg"`
}

type Config struct {
	PdfDir       string    `json:"pdfDir"` // 吋表 PDF 所在資料夾（只存在資料檔，不寫進程式）
	StartDate    string    `json:"startDate"`
	BaseStart    string    `json:"baseStart"` // 起始日留白時，接續原有排程所用的基準日
	Holidays     []string  `json:"holidays"`
	Table        []Band    `json:"table"`
	FSRList      []string  `json:"fsrList"`
	OldList      []string  `json:"oldList"`
	OldColorList []string  `json:"oldColorList"`
	TurnDays     int       `json:"turnDays"`
	PidBands     []PidBand `json:"pidBands"`  // P&ID：點數 → Move In 前幾天要完成
	PidV2From    string    `json:"pidV2From"` // 待轉 V2 只顯示 Move In 在這天以後的機台（預設 2026-12-01）
	PidDays      int       `json:"pidDays"`   // P&ID：每筆工作占幾個工作天（預設 1）
	Newbie       []Band2   `json:"newbie"`    // 新人派工上限：到職未滿 Months 個月 → 單台上限 Max 點
}

type Band2 struct {
	Months int     `json:"months"`
	Max    float64 `json:"max"`
}

func (c *Config) newbieTable() []Band2 {
	if len(c.Newbie) == 0 {
		return []Band2{{1, 20}, {2, 40}, {3, 50}}
	}
	return c.Newbie
}

// 到職日 joined（YYYY-MM-DD）在 ref 這天的單台點數上限；0＝不限
func (c *Config) newbieMax(joined string, ref time.Time) (float64, int) {
	if joined == "" {
		return 0, 0
	}
	j, err := time.Parse("2006-01-02", joined)
	if err != nil {
		return 0, 0
	}
	months := (ref.Year()-j.Year())*12 + int(ref.Month()) - int(j.Month())
	if ref.Day() < j.Day() {
		months--
	}
	if months < 0 {
		months = 0
	}
	for _, t := range c.newbieTable() {
		if months < t.Months {
			return t.Max, months
		}
	}
	return 0, months
}

type Row struct {
	BS   string  `json:"bs"`
	Pts  float64 `json:"pts"`
	Note string  `json:"note"`
	Done string  `json:"done"`
}

type Unit struct {
	Key           string  `json:"key"`
	Eq            string  `json:"eq"`
	Micap         string  `json:"micap"`
	Loc           string  `json:"loc"`
	Turn          string  `json:"turn"`
	Due0          string  `json:"due0"`
	Rows          []Row   `json:"rows"`
	Yellow        bool    `json:"yellow"`
	Grey          bool    `json:"grey"`
	Retreat       bool    `json:"retreat"`
	ISO           string  `json:"iso"`
	ISODue        string  `json:"isoDue"`
	OldOv         string  `json:"oldOv"` // 舊機台手動指定 yes／no
	FSROv         string  `json:"fsrOv"` // ""＝依名單判定；yes／no＝手動指定
	MinStart      string  `json:"minStart"`
	FixStart      string  `json:"fixStart"`
	FixEnd        string  `json:"fixEnd"`
	DaysOverride  int     `json:"daysOverride"`
	Delivered     bool    `json:"delivered"`
	DeliveredDate string  `json:"deliveredDate"`
	Person        string  `json:"person"`
	Sec           string  `json:"sec"`
	DeliveredTo   string  `json:"deliveredTo"`
	Logs          []Log   `json:"logs"`
	StatusLocked  bool    `json:"statusLocked"` // 鎖定狀態：工具列／編輯視窗不能改它的狀態
	Locked        bool    `json:"locked"`       // 鎖定排程：自動排序不會動它
	LockedFix     bool    `json:"lockedFix"`    // 固定期間是鎖定時自動寫入的（解除時一併清掉）
	Verify        string  `json:"verify"`       // ""＝未交付；self＝自主驗證（按「已交付」）；gt＝總套驗證中（按「檢查中」）
	GtAt          string  `json:"gtAt"`         // 進入總套驗證中的日期，滿 5 天自動移到已完成
	Prog          string  `json:"prog"`         // 管控表匯入：done＝完工；wip＝未完工（鎖定在未分配）；空白＝一般
	PipeP         float64 `json:"pipeP"`
	TestP         float64 `json:"testP"`
}

type Log struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type Block struct {
	Sec    string   `json:"sec"`
	Name   string   `json:"name"`
	Order  []string `json:"order"`
	Start  string   `json:"start"`
	Joined string   `json:"joined"` // 新人到職日（空白＝非新人）
	Stop   bool     `json:"stop"`   // 停止這個人該區的排程：自動分配、預排、自動排序都不會動他
	Home   string   `json:"home"`   // 支援中：原本所屬區域（空白＝不是支援）。這區沒有晚交時，自動併回原區域並刪除這個欄位
}

type Notice struct {
	ID       string      `json:"id"`
	At       string      `json:"at"`
	Date     string      `json:"date"`
	Micap    string      `json:"micap"`
	Eq       string      `json:"eq"`
	Secs     string      `json:"secs"`
	Ver      string      `json:"ver"`
	Text     string      `json:"text"`
	Done     bool        `json:"done"`
	Key      string      `json:"key,omitempty"`
	Prev     *NoticePrev `json:"prev,omitempty"` // 已交付前的狀態，編輯者「駁回」時還原
	Rejected bool        `json:"rejected,omitempty"`
}

// NoticePrev 一般模式按「已交付」之前的驗證狀態
type NoticePrev struct {
	Verify        string `json:"verify"`
	GtAt          string `json:"gtAt"`
	Retreat       bool   `json:"retreat"`
	DeliveredDate string `json:"deliveredDate"`
	DeliveredTo   string `json:"deliveredTo"`
}

// Feedback 使用者回報（任何人都能送出，編輯者在左側看到）
type Feedback struct {
	ID   string `json:"id"`
	At   string `json:"at"`
	By   string `json:"by"`
	Kind string `json:"kind"`
	Page string `json:"page"`
	Ver  string `json:"ver"`
	Text string `json:"text"`
	Done bool   `json:"done"`
}

type Project struct {
	Config       Config                 `json:"config"`
	Units        map[string]*Unit       `json:"units"`
	Blocks       []*Block               `json:"blocks"`
	Seq          int                    `json:"seq"`
	UpdatedAt    string                 `json:"updatedAt"`
	Requests     []Request              `json:"requests"`
	MinApp       string                 `json:"minApp"`
	Feedback     []Feedback             `json:"feedback"`
	Notices      []Notice               `json:"notices"` // 狀態變更通知（一般模式按「已交付」產生，編輯者在左側複製）
	PwdSalt      string                 `json:"pwdSalt"`
	PwdHash      string                 `json:"pwdHash"`
	UpdatedBy    string                 `json:"updatedBy"`
	Ctl          map[string]CtlRow      `json:"ctl"`        // 最近一次匯入的管控表內容（新增機台時用來自動帶入資料）
	Pid          map[string]*PidTask    `json:"pid"`        // P&ID 排點＋單線圖工作（key＝EQ|BG 或 EQ|SG）
	PidDisp      map[string]*PidDisp    `json:"pidDisp"`    // 派工進度表匯入的機台狀態
	PidPts       map[string]float64     `json:"pidPts"`     // 手動指定的點數（key＝EQ|BG／SG）
	PidDrawer    map[string]string      `json:"pidDrawer"`  // 狀態頁手選的繪製者：機台碼|BG／SG → 人名
	PidRemoved   []string               `json:"pidRemoved"` // P&ID 刪除的機台（切給別家）：重新匯入也不會加回來
	PidScope     map[string]string      `json:"pidScope"`   // P&ID 人員畫圖的範圍：A12／A3（空白＝全部區域）
	PidBack      map[string]bool        `json:"pidBack"`    // 已取消／備註切給別家，但確認還是我們家做的（機台碼|BG／SG）
	PidMoveIn    map[string]string      `json:"pidMoveIn"`  // 手動修正的 Move In（機台碼→日期），重新匯入也沿用
	PidStop      map[string]bool        `json:"pidStop"`    // P&ID 停止排程的人員
	PidTopSeq    int                    `json:"pidTopSeq"`
	PidCad       map[string]*PidCad     `json:"pidCad"`       // CAD 管控表（單線、V0、V1）匯入的每列資料
	PidKind      map[string]string      `json:"pidKind"`      // P&ID 人員負責類別：BG／SG（空白＝都可以）
	PidPeople    []string               `json:"pidPeople"`    // P&ID 繪製人員
	Removed      []string               `json:"removed"`      // 手動刪除的機台EQ，匯入管控表時不再自動加回來
	RemovedUnits map[string]RemovedUnit `json:"removedUnits"` // 刪除機台的備份（可從「已刪除」清單還原）
}

const dfmt = "2006-01-02"

func defaultConfig() Config {
	return Config{
		StartDate: "2026-12-21",
		Holidays: []string{"2026-12-25", "2027-01-01", "2027-02-04", "2027-02-05", "2027-02-08", "2027-02-09",
			"2027-02-10", "2027-03-01", "2027-04-02", "2027-04-05"},
		Table:        []Band{{1, 1, 1}, {5, 1.5, 2}, {10, 2.5, 3}, {16, 3.5, 4}, {26, 4.5, 5}, {51, 7, 7}},
		FSRList:      []string{},
		OldList:      []string{},
		OldColorList: []string{},
		TurnDays:     14,
	}
}

func inList(l []string, s string) bool {
	s = strings.ToUpper(strings.TrimSpace(s))
	for _, x := range l {
		if strings.ToUpper(strings.TrimSpace(x)) == s {
			return true
		}
	}
	return false
}

var micapFSR = regexp.MustCompile(`^\d{6}_\d+$`)

func (u *Unit) IsOld(c *Config) bool {
	switch u.OldOv {
	case "yes":
		return true
	case "no":
		return false
	}
	return inList(c.OldList, u.Eq)
}
func (u *Unit) IsOldColor(c *Config) bool {
	if u.OldOv != "" {
		return false
	}
	return inList(c.OldColorList, u.Eq)
}
func (u *Unit) IsFSR(c *Config) bool {
	switch u.FSROv {
	case "yes":
		return true
	case "no":
		return false
	}
	return inList(c.FSRList, u.Eq) || micapFSR.MatchString(strings.TrimSpace(u.Micap))
}

func (c *Config) holSet() map[string]bool {
	m := map[string]bool{}
	for _, h := range c.Holidays {
		m[strings.TrimSpace(h)] = true
	}
	return m
}

func isWork(d time.Time, h map[string]bool) bool {
	if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		return false
	}
	return !h[d.Format(dfmt)]
}

func nextWork(d time.Time, h map[string]bool) time.Time {
	for !isWork(d, h) {
		d = d.AddDate(0, 0, 1)
	}
	return d
}

// addWork: n workdays starting at start (inclusive) -> last day
func addWork(start time.Time, n int, h map[string]bool) time.Time {
	d := nextWork(start, h)
	for i := 1; i < n; i++ {
		d = nextWork(d.AddDate(0, 0, 1), h)
	}
	return d
}

func (c *Config) band(pts float64, bg bool) float64 {
	r := 0.0
	for _, b := range c.Table {
		if pts >= b.Min {
			if bg {
				r = b.BG
			} else {
				r = b.SG
			}
		}
	}
	return r
}

func (u *Unit) Days(c *Config) int {
	if u.DaysOverride > 0 {
		return u.DaysOverride
	}
	tot := 0.0
	for _, r := range u.Rows {
		tot += c.band(r.Pts, strings.ToUpper(r.BS) != "SG")
	}
	d := int(math.Ceil(tot - 1e-9))
	if d < 1 {
		d = 1
	}
	return d
}

func (u *Unit) Pts() float64 {
	t := 0.0
	for _, r := range u.Rows {
		t += r.Pts
	}
	return t
}

type Sched struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	Days   int    `json:"days"`
	Turn14 string `json:"turn14"`
	Delay  int    `json:"delay"`
	HasDel bool   `json:"hasDelay"`
	Early  string `json:"early"` // 鎖定排程的機台：前面機台提前後，本來可以提前到的開始日
}

func pd(s string) (time.Time, bool) {
	t, err := time.Parse(dfmt, strings.TrimSpace(s))
	return t, err == nil
}

func (u *Unit) turn14(c *Config) (time.Time, bool) {
	t, ok := pd(u.Turn)
	if !ok {
		return t, false
	}
	return t.AddDate(0, 0, c.TurnDays), true
}

func (p *Project) blockStart(b *Block) time.Time {
	if t, ok := pd(b.Start); ok {
		return t
	}
	t, ok := pd(p.Config.StartDate)
	if !ok {
		t, ok = pd(p.Config.BaseStart)
	}
	if !ok {
		t = time.Now()
	}
	return t
}

// schedule computes every block's unit periods.
func (p *Project) schedule() map[string]Sched {
	out := map[string]Sched{}
	h := p.Config.holSet()
	for _, b := range p.Blocks {
		if b.Name == "" {
			continue
		}
		cur := nextWork(p.blockStart(b), h)
		for _, k := range b.Order {
			u := p.Units[k]
			if u == nil {
				continue
			}
			days := u.Days(&p.Config)
			var s, e time.Time
			early := ""
			fs, ok1 := pd(u.FixStart)
			fe, ok2 := pd(u.FixEnd)
			if ok1 && ok2 && !(u.Locked && u.LockedFix) { // 舊版鎖定寫入的固定期間不再生效：鎖定只鎖位置，日期隨前面的機台前後移動
				s, e = fs, fe
				days = 0
				for d := fs; !d.After(fe); d = d.AddDate(0, 0, 1) {
					if isWork(d, h) {
						days++
					}
				}
			} else {
				s = cur
				if m, ok := pd(u.MinStart); ok && m.After(s) {
					s = m
				}
				s = nextWork(s, h)
				if u.Locked && u.LockedFix && ok1 { // 鎖定排程：前面機台提前時維持原本的開始日（不跟著往前）；往後延則照常順延
					if floor := nextWork(fs, h); floor.After(s) {
						early = s.Format(dfmt)
						s = floor
					}
				}
				e = addWork(s, days, h)
			}
			cur = nextWork(e.AddDate(0, 0, 1), h)
			sc := Sched{Start: s.Format(dfmt), End: e.Format(dfmt), Days: days, Early: early}
			if t, ok := u.turn14(&p.Config); ok {
				sc.Turn14 = t.Format(dfmt)
				sc.Delay = int(e.Sub(t).Hours() / 24)
				sc.HasDel = true
			}
			out[k] = sc
		}
	}
	return out
}

func (p *Project) findBlock(sec, name string) *Block {
	for _, b := range p.Blocks {
		if b.Sec == sec && b.Name == name {
			return b
		}
	}
	return nil
}

func (p *Project) ensureBlock(sec, name string) *Block {
	if b := p.findBlock(sec, name); b != nil {
		return b
	}
	b := &Block{Sec: sec, Name: name, Order: []string{}}
	p.Blocks = append(p.Blocks, b)
	return b
}

func (p *Project) removeFromBlocks(key string) {
	for _, b := range p.Blocks {
		n := b.Order[:0]
		for _, k := range b.Order {
			if k != key {
				n = append(n, k)
			}
		}
		b.Order = n
	}
}

func (p *Project) blockOf(key string) *Block {
	for _, b := range p.Blocks {
		for _, k := range b.Order {
			if k == key {
				return b
			}
		}
	}
	return nil
}

// 一般模式下拖曳產生的「變更請求」，要在編輯模式核准才會生效
type Request struct {
	ID     string `json:"id"`
	Type   string `json:"type"` // transfer 換人｜reorder 改順序
	Key    string `json:"key"`
	Eq     string `json:"eq"`
	From   string `json:"from"` // sec|name
	To     string `json:"to"`   // sec|name
	Index  int    `json:"index"`
	Reason string `json:"reason"`
	Joined string `json:"joined"` // 新增人員：新人到職日
	By     string `json:"by"`
	At     string `json:"at"`
	Status string `json:"status"` // 待處理｜已核准｜已退回
	Done   string `json:"done"`
}

// CtlRow 管控表裡一台機台的資料（新增機台時自動帶入）
type CtlRow struct {
	Eq     string  `json:"eq"`
	Micap  string  `json:"micap"`
	Loc    string  `json:"loc"`
	Turn   string  `json:"turn"`
	BG     float64 `json:"bg"`
	SG     float64 `json:"sg"`
	Note   string  `json:"note"`
	Sec    string  `json:"sec"`
	Pipe   float64 `json:"pipe"`
	Test   float64 `json:"test"`
	Done   bool    `json:"done"`
	MoveIn string  `json:"moveIn"`
	Single string  `json:"single"`
	Cad0   string  `json:"cad0"`
	Cad1   string  `json:"cad1"`
}

// 手動刪除的機台備份：還原時放回原本的區域「未分配」
type RemovedUnit struct {
	Sec  string `json:"sec"`
	Unit Unit   `json:"unit"`
}
