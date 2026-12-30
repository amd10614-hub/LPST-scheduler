package main

import (
	"fmt"
	"time"
)

// 支援中的人（Block.Home 有值）：目前所在區域已經沒有任何「晚交」時，
// 自動把他的機台併回原本區域、刪掉目前區域的欄位，並留下通知（要跟使用者講）。
func (p *Project) syncSupport() {
	sc := p.schedule()
	for _, b := range append([]*Block(nil), p.Blocks...) {
		if b.Name == "" || b.Home == "" || b.Home == b.Sec {
			continue
		}
		total, late := 0, 0
		for _, o := range p.Blocks {
			if o.Sec != b.Sec || o.Name == "" {
				continue
			}
			for _, k := range o.Order {
				if s, ok := sc[k]; ok {
					total++
					if s.HasDel && s.Delay > 0 {
						late++
					}
				}
			}
		}
		if total == 0 || late > 0 {
			continue
		}
		home := p.ensureBlock(b.Home, b.Name)
		n := len(b.Order)
		home.Order = append(home.Order, b.Order...)
		var nb []*Block
		for _, x := range p.Blocks {
			if x != b {
				nb = append(nb, x)
			}
		}
		p.Blocks = nb
		p.Seq++
		p.Notices = append(p.Notices, Notice{ID: fmt.Sprintf("sp%d", p.Seq), At: time.Now().Format("2006-01-02 15:04"), Date: time.Now().Format("2006-01-02"),
			Secs: "支援結束",
			Text: fmt.Sprintf("%s：%s 已經沒有晚交的機台，支援結束。他的 %d 台已併回 %s（排在最後面），%s 的欄位已刪除。", b.Name, secName(b.Sec), n, secName(b.Home), secName(b.Sec))})
		sc = p.schedule()
	}
}

func secName(s string) string {
	if s == "A12" {
		return "A1A2"
	}
	return "A3／A3M2"
}
