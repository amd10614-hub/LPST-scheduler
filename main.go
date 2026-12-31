package main

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/xuri/excelize/v2"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed default.json
var defaultJSON []byte

var (
	mu        sync.Mutex
	proj      *Project
	undoStack [][]byte
	savePath  string
	lastPing  = time.Now()
	pinged    bool
	byeAt     time.Time
	loadErr   string
	mode      = "后里" // 目前的廠區：后里／銅鑼P2（各自一份資料檔）
)

const dataNameP2 = "排程資料_銅鑼P2.xlsx"

// 目前資料夾裡，某個廠區的資料檔路徑
func modeFile(m string) string {
	dir := filepath.Dir(savePath)
	if m == "銅鑼P2" {
		return filepath.Join(dir, dataNameP2)
	}
	return filepath.Join(dir, dataName)
}

func emptyProject() *Project {
	p := &Project{Config: defaultConfig(), Units: map[string]*Unit{}}
	ensurePools(p)
	return p
}

func ensurePools(p *Project) {
	for _, sec := range []string{"A12", "A3"} {
		if p.findBlock(sec, "") == nil {
			p.Blocks = append([]*Block{{Sec: sec, Name: "", Order: []string{}}}, p.Blocks...)
		}
	}
}

func loadDefault() *Project {
	var p Project
	if err := json.Unmarshal(defaultJSON, &p); err != nil || p.Units == nil {
		p = Project{Config: defaultConfig(), Units: map[string]*Unit{}}
	}
	ensurePools(&p)
	return &p
}

var sessions = map[string]string{} // token → 發出時的密碼雜湊

func hashPwd(salt, pwd string) string {
	h := sha256.Sum256([]byte(salt + "|" + pwd))
	return hex.EncodeToString(h[:])
}

// 沒設定自訂密碼時，預設密碼是 1234
// 編輯密碼固定寫在程式裡
const editPassword = "5555"

func pwdState() (salt, hash string) {
	return "fixed", hashPwd("fixed", editPassword)
}

func authOK(r *http.Request) bool {
	_, cur := pwdState()
	h, ok := sessions[r.Header.Get("X-Token")]
	return ok && h == cur
}

func newToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var (
	lastMod  time.Time
	lastSize int64
	exeDir   string
)

// 資料檔位置：exe 旁的「資料路徑.txt」可寫共用資料夾（網路磁碟機或 UNC 路徑）；沒有就放在 exe 旁
// 共用資料夾：寫死在程式內，不能更改；留空則使用 exe 旁或「資料路徑.txt」
var defaultShared = `S:\2700-規劃設計處\2700-共用\04_台中區-美光\8.排程資料`

func dirReachable(d string) bool {
	st, err := os.Stat(d)
	return err == nil && st.IsDir()
}

const dataName = "排程資料.xlsx"

func resolveSavePath() string {
	if defaultShared != "" {
		return filepath.Join(defaultShared, dataName)
	}
	p := filepath.Join(exeDir, dataName)
	if _, e := os.Stat(filepath.Join(exeDir, "資料路徑.txt")); e != nil && defaultShared != "" {
		if st, err := os.Stat(defaultShared); err == nil && st.IsDir() { // 公共槽連得到：記成資料路徑，之後換版也沿用
			os.WriteFile(filepath.Join(exeDir, "資料路徑.txt"), []byte(defaultShared+"\r\n"), 0644)
		}
	}
	if b, err := os.ReadFile(filepath.Join(exeDir, "資料路徑.txt")); err == nil {
		t := strings.TrimPrefix(string(b), "\ufeff")
		for _, ln := range strings.Split(t, "\n") {
			ln = strings.Trim(strings.TrimSpace(ln), "\"'")
			if ln == "" {
				continue
			}
			if strings.HasSuffix(strings.ToLower(ln), ".json") {
				p = ln
			} else {
				p = filepath.Join(ln, dataName)
			}
			break
		}
	}
	return p
}

func statMark() {
	if st, err := os.Stat(savePath); err == nil {
		lastMod, lastSize = st.ModTime(), st.Size()
	}
}

// 檔案被別人改過就重新讀進來；回傳是否有更新
func refresh() bool {
	if defaultShared != "" && !dirReachable(defaultShared) {
		loadErr = "無法連到共用資料夾 " + defaultShared + "（請確認 S: 槽已連線）"
		return false
	}
	st, err := os.Stat(savePath)
	if err != nil {
		if defaultShared != "" && loadErr != "" { // 資料夾恢復連線、但裡面還沒有檔案：用目前的內容建立
			loadErr = ""
			save()
		}
		return false
	}
	if loadErr == "" && st.ModTime().Equal(lastMod) && st.Size() == lastSize {
		return false
	}
	var lastE error
	for i := 0; i < 3; i++ {
		p, err := loadProject(savePath)
		if err == nil && p.Units != nil && myVersion() != "0" && verGreater(p.MinApp, myVersion()) {
			// 資料檔已被較新版程式升級，舊版不能改（避免把新欄位洗掉）：唯讀並提示更新
			lastE = fmt.Errorf("資料檔已升級，需要 v%s 以上的程式才能使用，請點上方版本號更新", p.MinApp)
			break
		}
		if err == nil && p.Units != nil {
			ensurePools(p)
			proj = p
			undoStack = nil
			lastMod, lastSize = st.ModTime(), st.Size()
			loadErr = ""
			return true
		}
		lastE = err
		time.Sleep(200 * time.Millisecond)
	}
	if lastE != nil {
		loadErr = lastE.Error()
	}
	return false
}

// 依副檔名讀取：.xlsx（預設）或舊的 .json
func loadProject(path string) (*Project, error) {
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var p Project
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, err
		}
		return &p, nil
	}
	return importXlsx(path)
}

func lockShared() func() {
	lp := savePath + ".lock"
	for i := 0; i < 60; i++ {
		f, err := os.OpenFile(lp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			f.Close()
			return func() { os.Remove(lp) }
		}
		if st, e := os.Stat(lp); e == nil && time.Since(st.ModTime()) > 20*time.Second {
			os.Remove(lp)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() {}
}

// 每天第一次存檔前，把現有的檔案備份到「備份」資料夾（保留 14 份），避免被覆蓋後找不回來
func backupDaily() {
	if _, err := os.Stat(savePath); err != nil {
		return
	}
	dir := filepath.Join(filepath.Dir(savePath), "備份")
	dst := filepath.Join(dir, "排程資料_"+time.Now().Format("20060102")+".xlsx")
	if _, err := os.Stat(dst); err == nil {
		return
	}
	os.MkdirAll(dir, 0755)
	if b, err := os.ReadFile(savePath); err == nil && len(b) > 0 {
		os.WriteFile(dst, b, 0644)
	}
	if es, err := os.ReadDir(dir); err == nil && len(es) > 14 {
		for _, e := range es[:len(es)-14] {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// 資料格式需要的最低程式版本；之後若改了舊版看不懂的欄位，就把它調高，較舊的程式會自動變成唯讀並提示更新
const schemaMin = "1.70"

func save() error {
	if savePath == "" || proj == nil {
		return nil
	}
	proj.fixPoolZones()
	proj.syncLockNotices()
	proj.syncSupport()
	if verGreater(schemaMin, proj.MinApp) {
		proj.MinApp = schemaMin
	}
	host, _ := os.Hostname()
	proj.UpdatedAt, proj.UpdatedBy = time.Now().Format("2006-01-02 15:04:05"), host
	if strings.HasSuffix(strings.ToLower(savePath), ".json") {
		b, _ := json.MarshalIndent(proj, "", " ")
		tmp := savePath + ".tmp"
		if err := os.WriteFile(tmp, b, 0644); err != nil {
			return err
		}
		if err := os.Rename(tmp, savePath); err != nil {
			return err
		}
		statMark()
		return nil
	}
	backupDaily()
	tmp := filepath.Join(filepath.Dir(savePath), "~排程暫存.xlsx")
	if err := proj.exportXlsx(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, savePath); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("存檔失敗：檔案可能正被 Excel 開啟或沒有寫入權限，請關閉後再試")
	}
	statMark()
	return nil
}

type unitView struct {
	*Unit
	Sched
	Fsr      bool    `json:"fsr"`
	Old      bool    `json:"old"`
	OldColor bool    `json:"oldColor"`
	TotalPts float64 `json:"totalPts"`
	Block    string  `json:"block"`
}

// supportAway：這個人目前在別的區域「支援中」，原本的區域（b）就不能再幫他排程。回傳錯誤訊息，空白＝可以排。
func (p *Project) supportAway(b *Block) string {
	if b == nil || b.Name == "" {
		return ""
	}
	for _, x := range p.Blocks {
		if x != b && x.Name == b.Name && x.Home == b.Sec && x.Sec != b.Sec {
			return fmt.Sprintf("%s 目前在 %s 支援中，%s 不能再幫他排程（要先到 %s 取消支援）", b.Name, secName(x.Sec), secName(b.Sec), secName(x.Sec))
		}
	}
	return ""
}

func (p *Project) limitErr(b *Block, u *Unit) string {
	if b == nil || u == nil {
		return ""
	}
	mx, mo := p.Config.newbieMax(b.Joined, time.Now())
	if mx > 0 && u.Pts() > mx {
		return fmt.Sprintf("LIMIT:%s 到職第 %d 個月，單台上限 %v 點，%s 有 %v 點", b.Name, mo+1, mx, u.Eq, u.Pts())
	}
	return ""
}

type blockView struct {
	Away   string     `json:"away"` // 他正在別區支援中（這裡暫停排程）：別區代號
	Home   string     `json:"home"`
	Joined string     `json:"joined"`
	Stop   bool       `json:"stop"`
	Limit  float64    `json:"limit"`
	Month  int        `json:"month"`
	Sec    string     `json:"sec"`
	Name   string     `json:"name"`
	Start  string     `json:"start"`
	Units  []unitView `json:"units"`
	N      int        `json:"n"`
	Gen    float64    `json:"gen"`
	Fsr    float64    `json:"fsr"`
	Old    float64    `json:"old"`
	Finish string     `json:"finish"`
}

func buildState() map[string]interface{} {
	proj.Config.Newbie = proj.Config.newbieTable()
	sc := proj.schedule()
	bv := []blockView{}
	for _, b := range proj.Blocks {
		if b.Name == "" { // 未分配：完工的放最上面，未完工（鎖定）的在後
			var d, w []string
			for _, k := range b.Order {
				if u := proj.Units[k]; u != nil && u.Prog == "wip" {
					w = append(w, k)
				} else {
					d = append(d, k)
				}
			}
			b.Order = append(d, w...)
		}
		away := ""
		for _, x := range proj.Blocks {
			if x != b && x.Name == b.Name && b.Name != "" && x.Home == b.Sec && x.Sec != b.Sec {
				away = x.Sec
			}
		}
		v := blockView{Away: away, Home: b.Home, Sec: b.Sec, Name: b.Name, Start: b.Start, Joined: b.Joined, Stop: b.Stop, Units: []unitView{}}
		v.Limit, v.Month = proj.Config.newbieMax(b.Joined, time.Now())
		v.N, v.Gen, v.Fsr, v.Old = proj.blockStats(b)
		for _, k := range b.Order {
			u := proj.Units[k]
			if u == nil {
				continue
			}
			uv := unitView{Unit: u, Sched: sc[k], Fsr: u.IsFSR(&proj.Config), Old: u.IsOld(&proj.Config),
				OldColor: u.IsOldColor(&proj.Config), TotalPts: u.Pts(), Block: b.Sec + "|" + b.Name}
			v.Units = append(v.Units, uv)
			if sc[k].End > v.Finish {
				v.Finish = sc[k].End
			}
		}
		bv = append(bv, v)
	}
	del := proj.doneViews(time.Now())
	return map[string]interface{}{"config": proj.Config, "blocks": bv, "delivered": del, "undo": len(undoStack), "updatedAt": proj.UpdatedAt, "updatedBy": proj.UpdatedBy, "dataPath": savePath, "mode": mode, "version": myVersion(), "pathLocked": defaultShared != "", "loadErr": loadErr, "newer": newerTag, "locked": true, "requests": proj.Requests, "notices": proj.Notices, "feedback": proj.Feedback, "removed": removedList(), "cut": proj.cutList(), "pid": proj.pidView(time.Now())}
}

type op struct {
	Op     string          `json:"op"`
	Key    string          `json:"key"`
	Sec    string          `json:"sec"`
	Name   string          `json:"name"`
	To     string          `json:"to"`
	Dir    int             `json:"dir"`
	Index  int             `json:"index"`
	Date   string          `json:"date"`
	Unit   *Unit           `json:"unit"`
	Config *Config         `json:"config"`
	Start  string          `json:"start"`
	Extra  json.RawMessage `json:"extra"`
	Reason string          `json:"reason"`
	Joined string          `json:"joined"`
	Force  bool            `json:"force"`
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	By     string          `json:"by"`
	Ver    string          `json:"ver"`
	Text   string          `json:"text"`
	Keys   []string        `json:"keys"`
}

func sortKey(p *Project, u *Unit) (int, int, string) {
	cls := 0
	if u.IsFSR(&p.Config) || u.IsOld(&p.Config) {
		cls = 1
	}
	if t, ok := u.turn14(&p.Config); ok {
		return cls, 0, t.Format(dfmt)
	}
	d := u.Due0
	if d == "" {
		d = "9999-12-31"
	}
	return cls, 1, d
}

func keyLess(p *Project, a, b *Unit) bool {
	c1, h1, d1 := sortKey(p, a)
	c2, h2, d2 := sortKey(p, b)
	if c1 != c2 {
		return c1 < c2
	}
	if h1 != h2 {
		return h1 < h2
	}
	return d1 < d2
}

func insertByTurn(p *Project, b *Block, key string) {
	u := p.Units[key]
	for i, k := range b.Order {
		if x := p.Units[k]; x != nil && keyLess(p, u, x) {
			b.Order = append(b.Order[:i], append([]string{key}, b.Order[i:]...)...)
			return
		}
	}
	b.Order = append(b.Order, key)
}

func mdStr(s string) string {
	if len(s) >= 10 {
		return s[5:7] + "/" + s[8:10]
	}
	return s
}

func autoSort(p *Project, b *Block) {
	if b.Stop {
		return
	}
	// 已鎖定的機台留在原本的位置，其餘機台在剩下的位置裡依規則排序
	var free []string
	for _, k := range b.Order {
		if u := p.Units[k]; u == nil || !u.Locked {
			free = append(free, k)
		}
	}
	sort.SliceStable(free, func(i, j int) bool {
		a, bb := p.Units[free[i]], p.Units[free[j]]
		if a == nil || bb == nil {
			return false
		}
		if (a.Prog == "wip") != (bb.Prog == "wip") { // 預排的未完工機台永遠排最後
			return bb.Prog == "wip"
		}
		c1, h1, d1 := sortKey(p, a)
		c2, h2, d2 := sortKey(p, bb)
		if c1 != c2 {
			return c1 < c2
		}
		if h1 != h2 {
			return h1 < h2
		}
		return d1 < d2
	})
	n := 0
	for i, k := range b.Order {
		if u := p.Units[k]; u == nil || !u.Locked {
			b.Order[i] = free[n]
			n++
		}
	}
}

func setLock(p *Project, sc map[string]Sched, u *Unit, on bool) {
	if on && !u.Locked {
		u.Locked = true // 鎖定排程：位置不動（自動排序），日期維持鎖定當下；前面機台提前時不跟著往前（會跳通知），往後延則順延
		if u.FixStart == "" || u.FixEnd == "" {
			if x, ok := sc[u.Key]; ok && x.Start != "" {
				u.FixStart, u.FixEnd, u.LockedFix = x.Start, x.End, true
			}
		}
	} else if !on && u.Locked {
		u.Locked = false
		if u.LockedFix {
			u.FixStart, u.FixEnd, u.LockedFix = "", "", false
		}
	}
}

// 狀態互斥：先全部清掉，再套選到的那一個（none＝無狀態）
func applyMark(u *Unit, mark string) {
	u.Yellow, u.Retreat, u.Grey, u.FSROv, u.OldOv = false, false, false, "no", "no"
	if u.Verify != "" && mark != "self" && mark != "gt" {
		u.Verify, u.GtAt = "", ""
	}
	switch mark {
	case "yellow":
		u.Yellow = true
	case "fsr":
		u.FSROv = "yes"
	case "retreat":
		u.Retreat = true
	case "grey":
		u.Grey = true
	case "old":
		u.OldOv = "yes"
	case "self":
		u.Verify, u.GtAt = "self", ""
	case "gt":
		u.Verify = "gt"
		if u.GtAt == "" {
			u.GtAt = time.Now().Format("2006-01-02")
		}
	}
}

func apply(o op) error {
	switch o.Op {
	case "move":
		b := proj.blockOf(o.Key)
		if b == nil {
			return fmt.Errorf("找不到機台")
		}
		for i, k := range b.Order {
			if k == o.Key {
				j := i + o.Dir
				if j >= 0 && j < len(b.Order) {
					b.Order[i], b.Order[j] = b.Order[j], b.Order[i]
				}
				break
			}
		}
	case "moveTo": // 換人：依 Turn Over 時間自動排進對方的順序，並留下「誰轉來／原交期」備註
		parts := strings.SplitN(o.To, "|", 2)
		if len(parts) != 2 {
			return fmt.Errorf("目標錯誤")
		}
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		from := proj.blockOf(o.Key)
		orig := proj.schedule()[o.Key].End
		tb := proj.ensureBlock(parts[0], parts[1])
		if from == tb {
			return nil
		}
		if e := proj.supportAway(tb); e != "" {
			return fmt.Errorf("%s", e)
		}
		if e := proj.limitErr(tb, u); e != "" && !o.Force {
			return fmt.Errorf("%s", e)
		}
		proj.removeFromBlocks(o.Key)
		insertByTurn(proj, tb, o.Key)
		fn := "未分配"
		if from != nil && from.Name != "" {
			fn = from.Name
		}
		u.Logs = append(u.Logs, Log{At: time.Now().Format("2006-01-02 15:04"), Kind: "transfer",
			Text: fmt.Sprintf("由 %s 轉來；原交期 %s", fn, mdStr(orig))})
	case "reorder": // 拖曳改順序：必須填原因
		if strings.TrimSpace(o.Reason) == "" {
			return fmt.Errorf("請填寫更改順序的原因")
		}
		b := proj.blockOf(o.Key)
		u := proj.Units[o.Key]
		if b == nil || u == nil {
			return fmt.Errorf("找不到機台")
		}
		from := -1
		for i, k := range b.Order {
			if k == o.Key {
				from = i
			}
		}
		to := o.Index
		if to < 0 {
			to = 0
		}
		if to >= len(b.Order) {
			to = len(b.Order) - 1
		}
		if to == from {
			return nil
		}
		orig := proj.schedule()[o.Key].End
		b.Order = append(b.Order[:from], b.Order[from+1:]...)
		b.Order = append(b.Order[:to], append([]string{o.Key}, b.Order[to:]...)...)
		u.Logs = append(u.Logs, Log{At: time.Now().Format("2006-01-02 15:04"), Kind: "reorder",
			Text: fmt.Sprintf("調整順序（第 %d 位→第 %d 位）：%s；原交期 %s", from+1, to+1, strings.TrimSpace(o.Reason), mdStr(orig))})
	case "edit":
		u := proj.Units[o.Key]
		if u == nil || o.Unit == nil {
			return fmt.Errorf("找不到機台")
		}
		n := o.Unit
		u.Micap, u.Loc, u.Turn, u.Due0 = n.Micap, n.Loc, n.Turn, n.Due0
		u.Rows = n.Rows
		oy, og, or := u.Yellow, u.Grey, u.Retreat
		u.Yellow, u.Grey, u.Retreat, u.ISO, u.ISODue = n.Yellow, n.Grey, n.Retreat, n.ISO, n.ISODue
		if u.StatusLocked { // 鎖定狀態的機台，狀態不被編輯視窗改動
			u.Yellow, u.Grey, u.Retreat = oy, og, or
		}
		u.MinStart, u.FixStart, u.FixEnd, u.DaysOverride = n.MinStart, n.FixStart, n.FixEnd, n.DaysOverride
		if o.Joined != "" && !u.StatusLocked { // 編輯視窗改了狀態：與工具列相同的狀態規則
			applyMark(u, o.Joined)
		}
	case "request":
		if o.Type == "addPerson" || o.Type == "delPerson" { // 增減人員的請求
			by, nm := strings.TrimSpace(o.By), strings.TrimSpace(o.Name)
			if by == "" {
				return fmt.Errorf("請填寫你的名字")
			}
			if nm == "" {
				return fmt.Errorf("請輸入人名")
			}
			b := proj.findBlock(o.Sec, nm)
			if o.Type == "addPerson" && b != nil {
				return fmt.Errorf("%s 已經在名單裡了", nm)
			}
			if o.Type == "delPerson" {
				if b == nil {
					return fmt.Errorf("找不到這個人")
				}
				if len(b.Order) > 0 {
					return fmt.Errorf("%s 名下還有機台，請先移走才能刪除", nm)
				}
			}
			for _, q := range proj.Requests {
				if q.Status == "待處理" && q.Type == o.Type && q.Eq == nm && q.To == o.Sec+"|"+nm {
					return fmt.Errorf("已經有相同的請求在等待處理")
				}
			}
			proj.Seq++
			proj.Requests = append(proj.Requests, Request{ID: fmt.Sprintf("r%d", proj.Seq), Type: o.Type, Eq: nm, To: o.Sec + "|" + nm,
				From: o.Sec + "|" + nm, Joined: o.Joined, Reason: strings.TrimSpace(o.Reason), By: by,
				At: time.Now().Format("2006-01-02 15:04"), Status: "待處理"})
			break
		}
		if o.Type == "pidLayout" || o.Type == "pidDraw" || o.Type == "pidJobDone" { // P&ID 完成：等編輯者核准才生效
			t := proj.Pid[o.Key]
			if t == nil {
				return fmt.Errorf("找不到這筆工作")
			}
			by := strings.TrimSpace(o.By)
			if by == "" {
				return fmt.Errorf("請填寫你的名字")
			}
			for _, q := range proj.Requests {
				if q.Status == "待處理" && q.Key == o.Key && q.Type == o.Type {
					return fmt.Errorf("已經有相同的請求在等待處理")
				}
			}
			proj.Seq++
			proj.Requests = append(proj.Requests, Request{ID: fmt.Sprintf("r%d", proj.Seq), Type: o.Type, Key: o.Key, Eq: t.Eq + " " + t.BS,
				From: "pid", Reason: strings.TrimSpace(o.Reason), By: by, At: time.Now().Format("2006-01-02 15:04"), Status: "待處理"})
			break
		}
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		by := strings.TrimSpace(o.By)
		if by == "" {
			return fmt.Errorf("請填寫你的名字")
		}
		if o.Type == "reorder" && strings.TrimSpace(o.Reason) == "" {
			return fmt.Errorf("請填寫更改順序的原因")
		}
		from := proj.blockOf(o.Key)
		fs := ""
		if from != nil {
			fs = from.Sec + "|" + from.Name
		}
		for _, q := range proj.Requests {
			if q.Status == "待處理" && q.Key == o.Key && q.Type == o.Type && q.To == o.To && q.Index == o.Index {
				return fmt.Errorf("已經有相同的請求在等待處理")
			}
		}
		proj.Seq++
		proj.Requests = append(proj.Requests, Request{ID: fmt.Sprintf("r%d", proj.Seq), Type: o.Type, Key: o.Key, Eq: u.Eq,
			From: fs, To: o.To, Index: o.Index, Reason: strings.TrimSpace(o.Reason), By: by,
			At: time.Now().Format("2006-01-02 15:04"), Status: "待處理"})
	case "approveReq", "rejectReq":
		var q *Request
		for i := range proj.Requests {
			if proj.Requests[i].ID == o.ID {
				q = &proj.Requests[i]
			}
		}
		if q == nil || q.Status != "待處理" {
			return fmt.Errorf("這筆請求已處理或不存在")
		}
		if o.Op == "approveReq" {
			var e error
			if q.Type == "pidLayout" || q.Type == "pidDraw" {
				tp := "layout"
				if q.Type == "pidDraw" {
					tp = "draw"
				}
				e = apply(op{Op: "pidStep", Key: q.Key, Type: tp, Text: "on"})
			} else if q.Type == "pidJobDone" {
				e = apply(op{Op: "pidJobDone", Key: q.Key})
			} else if q.Type == "addPerson" || q.Type == "delPerson" {
				sp := strings.SplitN(q.To, "|", 2)
				e = apply(op{Op: q.Type, Sec: sp[0], Name: sp[1], Joined: q.Joined})
			} else if q.Type == "transfer" {
				e = apply(op{Op: "moveTo", Key: q.Key, To: q.To, Index: -1, Force: o.Force})
			} else {
				if b := proj.blockOf(q.Key); b == nil || b.Sec+"|"+b.Name != q.From {
					return fmt.Errorf("這台機台已經不在原本的位置，請退回這筆請求")
				}
				e = apply(op{Op: "reorder", Key: q.Key, Index: q.Index, Reason: q.Reason + "（" + q.By + " 請求）"})
			}
			if e != nil {
				return e
			}
			q.Status = "已核准"
			if u := proj.Units[q.Key]; u != nil && q.Type == "transfer" && len(u.Logs) > 0 {
				u.Logs[len(u.Logs)-1].Text += "（" + q.By + " 請求" + map[bool]string{true: "：" + q.Reason, false: ""}[q.Reason != ""] + "）"
			}
		} else {
			q.Status = "已退回"
		}
		q.Done = time.Now().Format("2006-01-02 15:04")
	case "setMark": // yellow｜fsr｜none
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		if u.StatusLocked {
			return fmt.Errorf("這台已鎖定狀態，先解除「鎖定狀態」才能改")
		}
		applyMark(u, o.Joined)
	case "lockStatus": // 鎖定狀態 toggle
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		u.StatusLocked = !u.StatusLocked
	case "lock": // on／off／toggle
		u := proj.Units[o.Key]
		if u == nil || proj.blockOf(o.Key) == nil || proj.blockOf(o.Key).Name == "" {
			return fmt.Errorf("只有已分配給人員的機台可以鎖定")
		}
		setLock(proj, proj.schedule(), u, o.Joined == "on" || (o.Joined != "off" && !u.Locked))
	case "stopBlock": // 停止／恢復這個人該區的排程（Joined＝on／off）
		b := proj.findBlock(o.Sec, o.Name)
		if b == nil || b.Name == "" {
			return fmt.Errorf("找不到這個人")
		}
		b.Stop = o.Joined == "on"
	case "lockBlock": // 整個人的排程一起鎖定／解除
		b := proj.findBlock(o.Sec, o.Name)
		if b == nil || b.Name == "" {
			return fmt.Errorf("找不到這個人")
		}
		sc := proj.schedule()
		for _, k := range b.Order {
			if u := proj.Units[k]; u != nil {
				setLock(proj, sc, u, o.Joined == "on")
			}
		}
	case "setIso":
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		u.ISO, u.ISODue = o.Joined, ""
		if o.Joined == "無" {
			u.ISODue = o.Date
		}
	case "setIsoBatch": // 批量設定 ISO 圖狀態（o.Keys；o.Joined＝有／無／空＝待確認；o.Date＝無的預計交付日）
		n := 0
		for _, k := range o.Keys {
			if u := proj.Units[k]; u != nil {
				u.ISO, u.ISODue = o.Joined, ""
				if o.Joined == "無" {
					u.ISODue = o.Date
				}
				n++
			}
		}
		if n == 0 {
			return fmt.Errorf("沒有選到機台")
		}
	case "deliver": // 已交付 → 自主驗證（留在原頁面，不移到已完成）
		u := proj.Units[o.Key]
		if u == nil || proj.blockOf(o.Key) == nil {
			return fmt.Errorf("找不到機台")
		}
		prev := &NoticePrev{Verify: u.Verify, GtAt: u.GtAt, Retreat: u.Retreat, DeliveredDate: u.DeliveredDate, DeliveredTo: u.DeliveredTo}
		u.Verify, u.GtAt, u.Retreat = "self", "", false
		u.DeliveredDate, u.DeliveredTo = o.Date, o.To
		secs := []string{}
		for _, r := range u.Rows {
			secs = append(secs, r.BS)
		}
		proj.Seq++
		proj.Notices = append(proj.Notices, Notice{ID: fmt.Sprintf("n%d", proj.Seq), At: time.Now().Format("2006-01-02 15:04"), Date: o.Date,
			Micap: u.Micap, Eq: u.Eq, Secs: strings.Join(secs, "/"), Ver: o.Ver, Text: o.Text, Key: o.Key, Prev: prev})
		if n := len(proj.Notices); n > 200 {
			proj.Notices = proj.Notices[n-200:]
		}
	case "editLog", "delLog": // 修改／刪除備註紀錄
		u := proj.Units[o.Key]
		if u == nil || o.Index < 0 || o.Index >= len(u.Logs) {
			return fmt.Errorf("找不到這筆備註")
		}
		if o.Op == "delLog" {
			u.Logs = append(u.Logs[:o.Index], u.Logs[o.Index+1:]...)
		} else {
			t := strings.TrimSpace(o.Text)
			if t == "" {
				return fmt.Errorf("備註不可空白（要刪除請按刪除）")
			}
			u.Logs[o.Index].Text = t
		}
	case "rejectNotice": // 編輯者駁回「已交付」：把機台還原成按之前的狀態
		var nt *Notice
		for i := range proj.Notices {
			if proj.Notices[i].ID == o.ID {
				nt = &proj.Notices[i]
			}
		}
		if nt == nil || nt.Done {
			return fmt.Errorf("這筆通知已處理或不存在")
		}
		if nt.Prev == nil || nt.Key == "" {
			return fmt.Errorf("這筆通知不能駁回")
		}
		if u := proj.Units[nt.Key]; u != nil {
			u.Verify, u.GtAt, u.Retreat = nt.Prev.Verify, nt.Prev.GtAt, nt.Prev.Retreat
			u.DeliveredDate, u.DeliveredTo = nt.Prev.DeliveredDate, nt.Prev.DeliveredTo
		}
		nt.Done, nt.Rejected = true, true
	case "feedback": // 使用者回報（一般模式也能送）
		t := strings.TrimSpace(o.Text)
		if t == "" {
			return fmt.Errorf("請寫下要回報的內容")
		}
		if len([]rune(t)) > 2000 {
			t = string([]rune(t)[:2000])
		}
		proj.Seq++
		cut := func(x string, n int) string {
			r := []rune(strings.TrimSpace(x))
			if len(r) > n {
				r = r[:n]
			}
			return string(r)
		}
		proj.Feedback = append(proj.Feedback, Feedback{ID: fmt.Sprintf("f%d", proj.Seq), At: time.Now().Format("2006-01-02 15:04"),
			By: cut(o.By, 30), Kind: cut(o.Type, 10), Page: cut(o.Sec, 40), Ver: myVersion(), Text: t})
		if n := len(proj.Feedback); n > 300 {
			proj.Feedback = proj.Feedback[n-300:]
		}
	case "doneFeedback":
		for i := range proj.Feedback {
			if proj.Feedback[i].ID == o.ID || o.ID == "*" {
				proj.Feedback[i].Done = true
			}
		}
	case "doneNotice": // 編輯者處理完（或清除）通知
		for i := range proj.Notices {
			if proj.Notices[i].ID == o.ID || o.ID == "*" {
				proj.Notices[i].Done = true
			}
		}
	case "check": // 檢查中 → 總套驗證中；滿 5 天自動移到已完成
		u := proj.Units[o.Key]
		if u == nil || proj.blockOf(o.Key) == nil {
			return fmt.Errorf("找不到機台")
		}
		u.Verify, u.GtAt = "gt", time.Now().Format("2006-01-02")
	case "undeliver": // 已完成頁的「退圖」：回到排程，變成退圖（紫色）。BG／SG 可分開退（o.Name＝BG／SG）
		u := proj.Units[o.Key]
		if u == nil {
			return fmt.Errorf("找不到機台")
		}
		b := proj.ensureBlock(u.Sec, u.Person)
		if i := strings.Index(o.To, "|"); i > 0 { // 退圖給指定的人（預設是原本的繪圖者）
			if tb := proj.findBlock(o.To[:i], o.To[i+1:]); tb != nil && tb.Name != "" {
				b = tb
			}
		}
		if e := proj.supportAway(b); e != "" {
			return fmt.Errorf("%s", e)
		}
		stamp := time.Now().Format("2006-01-02 15:04")
		if o.Name != "" && len(u.Rows) > 1 {
			idx := -1
			for i, r := range u.Rows {
				if r.BS == o.Name {
					idx = i
				}
			}
			if idx < 0 {
				return fmt.Errorf("找不到 %s", o.Name)
			}
			c := *u // 退圖的那一段另外成為一台機台，其餘仍留在已完成
			c.Rows = []Row{u.Rows[idx]}
			c.Logs = append(append([]Log{}, u.Logs...), Log{At: stamp, Kind: "retreat", Text: time.Now().Format("01/02") + " " + o.Name + " 退圖"})
			c.Delivered, c.Verify, c.GtAt, c.Retreat = false, "", "", true
			u.Rows = append(append([]Row{}, u.Rows[:idx]...), u.Rows[idx+1:]...)
			key := u.Key + "#" + o.Name
			for i := 2; proj.Units[key] != nil; i++ {
				key = fmt.Sprintf("%s#%s%d", u.Key, o.Name, i)
			}
			c.Key = key
			proj.Units[key] = &c
			b.Order = append(b.Order, key)
			break
		}
		u.Delivered, u.Verify, u.GtAt, u.Retreat = false, "", "", true
		u.Logs = append(u.Logs, Log{At: stamp, Kind: "retreat", Text: time.Now().Format("01/02") + " 退圖"})
		b.Order = append(b.Order, o.Key)
	case "add":
		if o.Unit == nil || o.Unit.Eq == "" {
			return fmt.Errorf("請輸入機台EQ")
		}
		nr := proj.Removed[:0]
		for _, x := range proj.Removed {
			if x != o.Unit.Eq {
				nr = append(nr, x)
			}
		}
		proj.Removed = nr
		n := o.Unit
		key := n.Eq + "|" + n.Micap
		for i := 2; proj.Units[key] != nil; i++ {
			key = fmt.Sprintf("%s|%s#%d", n.Eq, n.Micap, i)
		}
		n.Key = key
		proj.Units[key] = n
		b := proj.ensureBlock(o.Sec, o.Name)
		if e := proj.supportAway(b); e != "" {
			delete(proj.Units, key)
			return fmt.Errorf("%s", e)
		}
		if e := proj.limitErr(b, n); e != "" && !o.Force {
			delete(proj.Units, key)
			return fmt.Errorf("%s", e)
		}
		b.Order = append(b.Order, key)
	case "setSupport": // 支援：Joined＝原本所屬區域（A12／A3），空白＝取消支援
		b := proj.findBlock(o.Sec, o.Name)
		if b == nil || b.Name == "" {
			return fmt.Errorf("找不到這個人")
		}
		if o.Joined == b.Sec {
			return fmt.Errorf("原本所屬區域不能和目前區域一樣")
		}
		b.Home = o.Joined
	case "setJoined":
		b := proj.findBlock(o.Sec, o.Name)
		if b != nil {
			b.Joined = o.Joined
		}
	case "pidAssign", "pidJob", "pidJobDone", "pidStep", "pidSetKind", "pidDrawer", "pidLock", "pidLockCol", "pidStop", "pdfDir", "pidMoveYear", "pidBack", "pidSetScope", "pidRemove", "pidRestore", "pidPts", "pidDone", "pidAddPerson", "pidDelPerson", "pidAuto":
		return pidOp(o)
	case "remove":
		if u := proj.Units[o.Key]; u != nil && u.Eq != "" {
			found := false
			for _, x := range proj.Removed {
				if x == u.Eq {
					found = true
				}
			}
			if !found {
				proj.Removed = append(proj.Removed, u.Eq)
			}
		}
		if u := proj.Units[o.Key]; u != nil && u.Eq != "" {
			sec := ""
			if b := proj.blockOf(o.Key); b != nil {
				sec = b.Sec
			}
			if proj.RemovedUnits == nil {
				proj.RemovedUnits = map[string]RemovedUnit{}
			}
			proj.RemovedUnits[u.Eq] = RemovedUnit{Sec: sec, Unit: *u}
		}
		proj.removeFromBlocks(o.Key)
		delete(proj.Units, o.Key)
	case "restoreRemoved": // Name＝機台EQ：從「已刪除」清單還原，放回原區域的未分配
		eq := o.Name
		nr := proj.Removed[:0]
		for _, x := range proj.Removed {
			if x != eq {
				nr = append(nr, x)
			}
		}
		proj.Removed = nr
		if ru, ok := proj.RemovedUnits[eq]; ok {
			u := ru.Unit
			if _, exists := proj.Units[u.Key]; !exists && ru.Sec != "" {
				cp := u
				proj.Units[u.Key] = &cp
				pool := proj.ensureBlock(ru.Sec, "")
				pool.Order = append(pool.Order, u.Key)
			}
			delete(proj.RemovedUnits, eq)
		}
	case "autosort":
		b := proj.findBlock(o.Sec, o.Name)
		if b != nil {
			autoSort(proj, b)
		}
	case "autosortAll":
		for _, b := range proj.Blocks {
			if o.Sec == "" || b.Sec == o.Sec {
				autoSort(proj, b)
			}
		}
	case "addPerson":
		if strings.TrimSpace(o.Name) == "" {
			return fmt.Errorf("請輸入人名")
		}
		proj.ensureBlock(o.Sec, strings.TrimSpace(o.Name)).Joined = o.Joined
	case "delPerson":
		b := proj.findBlock(o.Sec, o.Name)
		if b != nil && len(b.Order) > 0 {
			return fmt.Errorf("這個人名下還有機台，請先移走")
		}
		n := proj.Blocks[:0]
		for _, x := range proj.Blocks {
			if x != b {
				n = append(n, x)
			}
		}
		proj.Blocks = n
	case "setStart":
		b := proj.findBlock(o.Sec, o.Name)
		if b != nil {
			b.Start = o.Start
		}
	case "autoAssign": // 未分配（Name=="") 的完工機台，逐台分給「最早做完」的人
		assignPool(o.Sec, false)
	case "autoAssignWip": // 預排未完工機台：把未分配裡未完工的機台也排進人員（排在最後面、維持灰色鎖定；完工後自動變一般機台）
		assignPool(o.Sec, true)
	case "config":
		if o.Config != nil {
			old := proj.Config
			proj.Config = *o.Config
			proj.Config.PdfDir = old.PdfDir
			if proj.Config.StartDate == "" { // 留白＝接續原有排程（沿用先前的起始日）
				proj.Config.BaseStart = old.StartDate
				if proj.Config.BaseStart == "" {
					proj.Config.BaseStart = old.BaseStart
				}
			} else {
				proj.Config.BaseStart = ""
			}
		}
	case "reset":
		proj = loadDefault()
	default:
		return fmt.Errorf("未知操作 %s", o.Op)
	}
	return nil
}

var appMode bool // 以獨立視窗（Edge／Chrome 應用程式模式）開啟：視窗關閉即結束程式

func findAppBrowser() string {
	pf, pf86, la := os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LocalAppData")
	for _, c := range []string{
		filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(pf, `Google\Chrome\Application\chrome.exe`),
		filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`),
		filepath.Join(la, `Google\Chrome\Application\chrome.exe`),
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func openBrowser(url string) {
	if os.Getenv("SCHED_APPMODE") == "1" {
		appMode = true
		return
	}
	switch runtime.GOOS {
	case "windows":
		if b := findAppBrowser(); b != "" {
			prof := filepath.Join(os.Getenv("LocalAppData"), "排程助手", "profile")
			os.MkdirAll(prof, 0755)
			cmd := exec.Command(b, "--app="+url, "--window-size=1500,900", "--user-data-dir="+prof,
				"--no-first-run", "--no-default-browser-check", "--disable-features=Translate")
			if cmd.Start() == nil {
				appMode = true
				return
			}
		}
		exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		exec.Command("open", url).Start()
	default:
		exec.Command("xdg-open", url).Start()
	}
}

func jsonOut(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

func main() {
	importPath := flag.String("import", "", "匯入 xlsx 並輸出專案 JSON（建置用）")
	outPath := flag.String("out", "", "輸出路徑")
	exportPath := flag.String("export", "", "把專案匯出成 xlsx（測試用）")
	dump := flag.String("dump", "", "輸出專案排程結果（測試用）")
	flag.Parse()

	if *importPath != "" {
		p, err := importXlsx(*importPath)
		if err != nil {
			fmt.Println("錯誤:", err)
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(p, "", " ")
		os.WriteFile(*outPath, b, 0644)
		fmt.Println("units:", len(p.Units), "blocks:", len(p.Blocks))
		return
	}
	if *dump != "" {
		b, _ := os.ReadFile(*dump)
		var p Project
		json.Unmarshal(b, &p)
		sc := p.schedule()
		for _, bl := range p.Blocks {
			for _, k := range bl.Order {
				u := p.Units[k]
				for _, r := range u.Rows {
					fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\t%d\n", bl.Sec, bl.Name, u.Eq, r.BS, sc[k].Start, sc[k].End, sc[k].Days)
				}
			}
		}
		return
	}
	if *exportPath != "" {
		proj = loadDefault()
		if err := proj.exportXlsx(*exportPath); err != nil {
			fmt.Println("錯誤:", err)
			os.Exit(1)
		}
		return
	}

	go watchUpdates()
	if selfUpdate() {
		return
	}
	exe, _ := os.Executable()
	exeDir = filepath.Dir(exe)
	savePath = resolveSavePath()
	if defaultShared != "" && !dirReachable(defaultShared) {
		// 連不到共用資料夾：不改用本機資料，避免大家看到不同的內容
		loadErr = "無法連到共用資料夾 " + defaultShared + "（請確認 S: 槽已連線）"
		proj = loadDefault()
	} else if _, e := os.Stat(savePath); e != nil { // 新位置還沒有 Excel：若有舊的 JSON 就轉過來
		old := filepath.Join(filepath.Dir(savePath), "排程專案.json")
		if p, err := loadProject(old); err == nil && p.Units != nil {
			ensurePools(p)
			proj = p
			save()
		}
	} else {
		var p *Project
		var err error
		for i := 0; i < 4; i++ {
			if p, err = loadProject(savePath); err == nil && p.Units != nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err == nil && p != nil && p.Units != nil && myVersion() != "0" && verGreater(p.MinApp, myVersion()) {
			loadErr = fmt.Sprintf("資料檔已升級，需要 v%s 以上的程式才能使用，請點上方版本號更新", p.MinApp)
			proj = loadDefault()
		} else if err == nil && p != nil && p.Units != nil {
			ensurePools(p)
			proj = p
		} else {
			// 檔案存在但讀不進來（例如正被 Excel 開著）：絕不覆蓋它，先以唯讀狀態啟動，之後自動重試
			if err != nil {
				loadErr = err.Error()
			} else {
				loadErr = "檔案內容不是排程助手的資料"
			}
			proj = loadDefault()
		}
	}
	if proj == nil {
		proj = loadDefault()
		if loadErr == "" {
			save()
		}
	}
	statMark()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	mux.HandleFunc("/api/mode", func(w http.ResponseWriter, r *http.Request) { // 切換廠區：后里／銅鑼P2（各自一份資料）
		mu.Lock()
		defer mu.Unlock()
		var in struct{ Mode string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Mode != "后里" && in.Mode != "銅鑼P2" {
			jsonOut(w, map[string]interface{}{"error": "不認得的廠區"})
			return
		}
		if in.Mode != mode {
			if loadErr == "" {
				unlock := lockShared()
				save()
				unlock()
			}
			mode = in.Mode
			savePath = modeFile(mode)
			undoStack = nil
			if _, err := os.Stat(savePath); err != nil { // 這個廠區還沒有資料檔：建立空白的
				proj = emptyProject()
				loadErr = ""
				unlock := lockShared()
				save()
				unlock()
				statMark()
			} else {
				lastMod, lastSize = time.Time{}, 0
				loadErr = ""
				if !refresh() && loadErr == "" {
					loadErr = "這個廠區的資料檔讀取失敗"
				}
			}
		}
		jsonOut(w, map[string]interface{}{"state": buildState()})
	})
	mux.HandleFunc("/api/copypdf", handleCopyPdf)
	mux.HandleFunc("/api/ctl", func(w http.ResponseWriter, r *http.Request) { // 依機台碼／Micap 查管控表
		mu.Lock()
		defer mu.Unlock()
		eq := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("eq")))
		mic := strings.TrimSpace(r.URL.Query().Get("micap"))
		out := map[string]any{"count": len(proj.Ctl), "found": false}
		for k, v := range proj.Ctl {
			if (eq != "" && strings.ToUpper(k) == eq) || (eq == "" && mic != "" && v.Micap == mic) {
				out["found"], out["row"] = true, v
				break
			}
		}
		jsonOut(w, out)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		refresh()
		if loadErr == "" && proj.autoFinish(time.Now()) {
			unlock := lockShared()
			save()
			unlock()
		}
		jsonOut(w, buildState())
	})
	mux.HandleFunc("/api/op", func(w http.ResponseWriter, r *http.Request) {
		var o op
		if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		unlock := lockShared()
		defer unlock()
		refresh()
		if loadErr != "" {
			jsonOut(w, map[string]interface{}{"error": "資料檔讀取失敗，目前無法修改：" + loadErr + "（請確認檔案沒有被 Excel 開著，程式會自動重試）", "state": buildState()})
			return
		}
		if o.Op != "request" && o.Op != "feedback" && o.Op != "deliver" && o.Op != "check" && !authOK(r) {
			jsonOut(w, map[string]interface{}{"error": "NEEDPWD", "state": buildState()})
			return
		}
		if proj.autoFinish(time.Now()) {
			save()
		}
		if o.Op == "noop" {
			jsonOut(w, map[string]interface{}{"state": buildState()})
			return
		}
		if o.Op == "undo" {
			if n := len(undoStack); n > 0 {
				var p Project
				if json.Unmarshal(undoStack[n-1], &p) == nil {
					proj = &p
					if proj.Units == nil {
						proj.Units = map[string]*Unit{}
					}
				}
				undoStack = undoStack[:n-1]
				save()
			}
			jsonOut(w, map[string]interface{}{"state": buildState()})
			return
		}
		snap, _ := json.Marshal(proj)
		if err := apply(o); err != nil {
			var p Project
			if json.Unmarshal(snap, &p) == nil { // 失敗就整個還原，避免半套
				proj = &p
			}
			jsonOut(w, map[string]interface{}{"error": err.Error(), "state": buildState()})
			return
		}
		if err := save(); err != nil {
			var p Project
			if json.Unmarshal(snap, &p) == nil {
				proj = &p
			}
			jsonOut(w, map[string]interface{}{"error": err.Error(), "state": buildState()})
			return
		}
		undoStack = append(undoStack, snap)
		if len(undoStack) > 60 {
			undoStack = undoStack[1:]
		}
		jsonOut(w, map[string]interface{}{"state": buildState()})
	})
	mux.HandleFunc("/api/datapath", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Path string }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		if defaultShared != "" {
			jsonOut(w, map[string]interface{}{"error": "資料位置已鎖定在程式內，無法更改"})
			return
		}
		pth := strings.Trim(strings.TrimSpace(in.Path), "\"'")
		txt := filepath.Join(exeDir, "資料路徑.txt")
		if pth == "" {
			os.Remove(txt)
		} else if err := os.WriteFile(txt, []byte(pth+"\r\n"), 0644); err != nil {
			jsonOut(w, map[string]interface{}{"error": "無法寫入設定：" + err.Error()})
			return
		}
		np := resolveSavePath()
		if st, err := os.Stat(np); err == nil && st.Size() > 0 { // 新位置已有資料：改用它（大家共用的那份）
			savePath = np
			lastMod, lastSize = time.Time{}, 0
			refresh()
		} else { // 新位置還沒有資料：有舊的 JSON 就轉過來，否則把目前的資料放過去
			savePath = np
			if p, err := loadProject(filepath.Join(filepath.Dir(np), "排程專案.json")); err == nil && p.Units != nil {
				ensurePools(p)
				proj = p
			}
			save()
			if _, err := os.Stat(np); err != nil {
				jsonOut(w, map[string]interface{}{"error": "這個位置無法寫入，請確認資料夾存在、有寫入權限"})
				return
			}
		}
		undoStack = nil
		jsonOut(w, map[string]interface{}{"state": buildState()})
	})
	mux.HandleFunc("/api/ctlimport", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		unlock := lockShared()
		defer unlock()
		refresh()
		if loadErr != "" {
			jsonOut(w, map[string]interface{}{"error": "資料檔讀取失敗，目前無法匯入：" + loadErr})
			return
		}
		if !authOK(r) {
			jsonOut(w, map[string]interface{}{"error": "NEEDPWD"})
			return
		}
		r.ParseMultipartForm(256 << 20)
		file, _, err := r.FormFile("file")
		if err != nil {
			jsonOut(w, map[string]interface{}{"error": "沒收到檔案"})
			return
		}
		defer file.Close()
		tmp, _ := os.CreateTemp("", "ctl*.xlsx")
		io.Copy(tmp, file)
		tmp.Close()
		defer os.Remove(tmp.Name())
		snap, _ := json.Marshal(proj)
		res, err := proj.importCtl(tmp.Name(), strings.TrimSpace(r.FormValue("cutoff")))
		restore := func() {
			var p Project
			if json.Unmarshal(snap, &p) == nil {
				proj = &p
			}
		}
		if err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		if err := save(); err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		undoStack = append(undoStack, snap)
		jsonOut(w, map[string]interface{}{"state": buildState(), "res": res})
	})
	mux.HandleFunc("/api/pidimport", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		unlock := lockShared()
		defer unlock()
		refresh()
		if loadErr != "" {
			jsonOut(w, map[string]interface{}{"error": "資料檔讀取失敗，目前無法匯入：" + loadErr})
			return
		}
		if !authOK(r) {
			jsonOut(w, map[string]interface{}{"error": "NEEDPWD"})
			return
		}
		r.ParseMultipartForm(256 << 20)
		file, _, err := r.FormFile("file")
		if err != nil {
			jsonOut(w, map[string]interface{}{"error": "沒收到檔案"})
			return
		}
		defer file.Close()
		tmp, _ := os.CreateTemp("", "pid*.xlsx")
		io.Copy(tmp, file)
		tmp.Close()
		defer os.Remove(tmp.Name())
		snap, _ := json.Marshal(proj)
		res, err := proj.importDispatch(tmp.Name())
		restore := func() {
			var p Project
			if json.Unmarshal(snap, &p) == nil {
				proj = &p
			}
		}
		if err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		if err := save(); err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		undoStack = append(undoStack, snap)
		jsonOut(w, map[string]interface{}{"state": buildState(), "res": res})
	})
	mux.HandleFunc("/api/cadimport", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		unlock := lockShared()
		defer unlock()
		refresh()
		if loadErr != "" {
			jsonOut(w, map[string]interface{}{"error": "資料檔讀取失敗，目前無法匯入：" + loadErr})
			return
		}
		if !authOK(r) {
			jsonOut(w, map[string]interface{}{"error": "NEEDPWD"})
			return
		}
		r.ParseMultipartForm(256 << 20)
		file, _, err := r.FormFile("file")
		if err != nil {
			jsonOut(w, map[string]interface{}{"error": "沒收到檔案"})
			return
		}
		defer file.Close()
		tmp, _ := os.CreateTemp("", "cad*.xlsx")
		io.Copy(tmp, file)
		tmp.Close()
		defer os.Remove(tmp.Name())
		snap, _ := json.Marshal(proj)
		res, err := proj.importCad(tmp.Name())
		restore := func() {
			var p Project
			if json.Unmarshal(snap, &p) == nil {
				proj = &p
			}
		}
		if err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		if err := save(); err != nil {
			restore()
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		undoStack = append(undoStack, snap)
		jsonOut(w, map[string]interface{}{"state": buildState(), "res": res})
	})
	mux.HandleFunc("/api/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" { // 立即更新並重新啟動
			if selfUpdate() {
				jsonOut(w, map[string]interface{}{"ok": true})
				go func() { time.Sleep(1500 * time.Millisecond); os.Exit(0) }()
				return
			}
			jsonOut(w, map[string]interface{}{"error": "更新失敗（連不到 GitHub、或檔案被占用），請稍後再試"})
			return
		}
		jsonOut(w, map[string]interface{}{"version": myVersion(), "newer": checkNewer()})
	})
	mux.HandleFunc("/api/auth", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Pwd string }
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		refresh()
		salt, cur := pwdState()
		if hashPwd(salt, in.Pwd) == cur {
			t := newToken()
			sessions[t] = cur
			jsonOut(w, map[string]interface{}{"token": t})
			return
		}
		jsonOut(w, map[string]interface{}{"error": "密碼錯誤"})
	})
	mux.HandleFunc("/api/authcheck", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := authOK(r)
		mu.Unlock()
		jsonOut(w, map[string]interface{}{"ok": ok})
	})
	mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastPing = time.Now()
		pinged = true
		mu.Unlock()
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/api/bye", func(w http.ResponseWriter, r *http.Request) { // 視窗關閉（重新整理時會馬上又 ping）
		mu.Lock()
		byeAt = time.Now()
		mu.Unlock()
	})
	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("bye"))
		go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
	})
	mux.HandleFunc("/api/export.xlsx", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		tmp := filepath.Join(os.TempDir(), fmt.Sprintf("sched_%d.xlsx", time.Now().UnixNano()))
		defer os.Remove(tmp)
		if err := proj.exportXlsx(tmp); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		b, _ := os.ReadFile(tmp)
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", urlEnc("排程-"+time.Now().Format("20060102")+".xlsx")))
		w.Write(b)
	})
	mux.HandleFunc("/api/project.json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.MarshalIndent(proj, "", " ")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", urlEnc("排程專案-"+time.Now().Format("20060102")+".json")))
		w.Write(b)
	})
	mux.HandleFunc("/api/export.pptx", handlePptx)
	mux.HandleFunc("/api/sniff", func(w http.ResponseWriter, r *http.Request) { // 判斷拖入的是工程管控表還是專案檔
		r.ParseMultipartForm(256 << 20)
		file, hdr, err := r.FormFile("file")
		if err != nil {
			jsonOut(w, map[string]interface{}{"error": "沒有收到檔案"})
			return
		}
		defer file.Close()
		if strings.HasSuffix(strings.ToLower(hdr.Filename), ".json") {
			jsonOut(w, map[string]interface{}{"kind": "project"})
			return
		}
		tmp, _ := os.CreateTemp("", "sn*.xlsx")
		io.Copy(tmp, file)
		tmp.Close()
		defer os.Remove(tmp.Name())
		f, err := excelize.OpenFile(tmp.Name())
		if err != nil {
			jsonOut(w, map[string]interface{}{"kind": "unknown"})
			return
		}
		defer f.Close()
		kind := "unknown"
		for _, s := range f.GetSheetList() {
			if s == ctlSheet {
				kind = "ctl"
				break
			}
			if strings.Contains(s, "單線") && strings.Contains(s, "V0") && strings.Contains(s, "管控表") {
				kind = "cad"
				break
			}
			if s == dispSheet {
				kind = "dispatch"
				break
			}
			if s == "_meta" || s == "個人排程" {
				kind = "project"
			}
		}
		jsonOut(w, map[string]interface{}{"kind": kind})
	})
	mux.HandleFunc("/api/import", func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(64 << 20)
		file, hdr, err := r.FormFile("file")
		if err != nil {
			jsonOut(w, map[string]interface{}{"error": "沒有收到檔案"})
			return
		}
		defer file.Close()
		data, _ := io.ReadAll(file)
		var np *Project
		if strings.HasSuffix(strings.ToLower(hdr.Filename), ".json") {
			var p Project
			if err := json.Unmarshal(data, &p); err != nil || p.Units == nil {
				jsonOut(w, map[string]interface{}{"error": "不是有效的專案檔"})
				return
			}
			ensurePools(&p)
			np = &p
		} else {
			tmp := filepath.Join(os.TempDir(), fmt.Sprintf("imp_%d.xlsx", time.Now().UnixNano()))
			os.WriteFile(tmp, data, 0600)
			defer os.Remove(tmp)
			p, err := importXlsx(tmp)
			if err != nil {
				jsonOut(w, map[string]interface{}{"error": err.Error()})
				return
			}
			ensurePools(p)
			np = p
		}
		mu.Lock()
		defer mu.Unlock()
		if !authOK(r) {
			jsonOut(w, map[string]interface{}{"error": "NEEDPWD"})
			return
		}
		unlock := lockShared()
		defer unlock()
		if len(np.Units) == 0 {
			jsonOut(w, map[string]interface{}{"error": "匯入的檔案裡沒有任何機台資料"})
			return
		}
		np.PwdSalt, np.PwdHash = proj.PwdSalt, proj.PwdHash
		old := proj
		proj = np
		if err := save(); err != nil {
			proj = old
			jsonOut(w, map[string]interface{}{"error": err.Error()})
			return
		}
		loadErr = ""
		nd := 0
		for _, u := range np.Units {
			if u.Delivered {
				nd++
			}
		}
		jsonOut(w, map[string]interface{}{"state": buildState(), "units": len(np.Units), "delivered": nd})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Println("排程助手已啟動：", url)
	go func() {
		wait := 300 * time.Millisecond
		if os.Getenv("SCHED_RELAUNCH") == "1" { // 剛更新完：等舊程式與舊視窗完全關閉，Edge 才不會把新視窗吃掉
			wait = 4 * time.Second
		}
		time.Sleep(wait)
		openBrowser(url)
	}()
	go func() { // 瀏覽器關閉後自動結束
		for {
			time.Sleep(5 * time.Second)
			mu.Lock()
			idle := time.Since(lastPing)
			p := pinged
			bye, lp := byeAt, lastPing
			am := appMode
			mu.Unlock()
			if am && !bye.IsZero() && lp.Before(bye) && time.Since(bye) > 6*time.Second {
				os.Exit(0) // 獨立視窗已關閉
			}
			// 視窗縮小／電腦休眠時瀏覽器會暫停計時器、ping 會停，不能因此就結束程式（否則視窗還在但連不到）。
			// 獨立視窗模式只看「視窗關閉」；一般瀏覽器分頁模式放寬到 30 分鐘沒 ping 才結束。
			if (!am && p && idle > 30*time.Minute) || (!p && idle > 120*time.Second) {
				os.Exit(0)
			}
		}
	}()
	http.Serve(ln, mux)
}

func urlEnc(s string) string {
	var sb strings.Builder
	for _, b := range []byte(s) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' {
			sb.WriteByte(b)
		} else {
			sb.WriteString(fmt.Sprintf("%%%02X", b))
		}
	}
	return sb.String()
}

// 未分配 → 人員。wip=false：完工機台；wip=true：未完工機台（預排）。
func assignPool(sec string, wip bool) {
	pool := proj.findBlock(sec, "")
	if pool == nil {
		return
	}
	for _, b := range proj.Blocks { // 「職等考-人名」不排程：已被預排進去的未完工機台退回未分配
		if b.Sec == sec && isExamPerson(b.Name) {
			var keep []string
			for _, k := range b.Order {
				if u := proj.Units[k]; u != nil && u.Prog == "wip" {
					pool.Order = append(pool.Order, k)
				} else {
					keep = append(keep, k)
				}
			}
			b.Order = keep
		}
	}
	keys, rest := []string{}, []string{}
	for _, k := range pool.Order {
		if u := proj.Units[k]; u != nil && (u.Prog == "wip") == wip {
			keys = append(keys, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.SliceStable(keys, func(i, j int) bool { return keyLess(proj, proj.Units[keys[i]], proj.Units[keys[j]]) })
	pool.Order = rest
	place := func(b *Block, k string) { // 完工機台插在預排的未完工機台前面
		if wip {
			b.Order = append(b.Order, k)
			return
		}
		at := len(b.Order)
		for at > 0 {
			if u := proj.Units[b.Order[at-1]]; u != nil && u.Prog == "wip" {
				at--
			} else {
				break
			}
		}
		b.Order = append(b.Order[:at], append([]string{k}, b.Order[at:]...)...)
	}
	for _, k := range keys {
		best, bestEnd := (*Block)(nil), "9999"
		for _, b := range proj.Blocks {
			if b.Sec != sec || b.Name == "" || b.Stop || isExamPerson(b.Name) || proj.supportAway(b) != "" || proj.limitErr(b, proj.Units[k]) != "" {
				continue
			}
			place(b, k)
			end := proj.schedule()[k].End
			b.Order = removeKey(b.Order, k)
			if end < bestEnd {
				best, bestEnd = b, end
			}
		}
		if best == nil {
			pool.Order = append(pool.Order, k)
		} else {
			place(best, k)
		}
	}
}

func removeKey(o []string, k string) []string {
	var n []string
	for _, x := range o {
		if x != k {
			n = append(n, x)
		}
	}
	return n
}

// 職等考的人（名字以「職等考」開頭）：自動分配／預排都不排給他
func isExamPerson(name string) bool { return strings.HasPrefix(strings.TrimSpace(name), "職等考") }

// 已刪除機台清單（有備份的可以直接還原；沒有備份的還原後要重新匯入管控表或「新增機台」）
func removedList() []map[string]interface{} {
	out := []map[string]interface{}{}
	for _, eq := range proj.Removed {
		_, ok := proj.RemovedUnits[eq]
		out = append(out, map[string]interface{}{"eq": eq, "snap": ok})
	}
	return out
}
