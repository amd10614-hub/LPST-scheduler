package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// 鎖定排程的機台：前面的機台點數變少、時間往前移時，鎖定的機台維持原日期，並產生通知提醒（解除鎖定才會一起往前）。
func (p *Project) syncLockNotices() {
	sc := p.schedule()
	want := map[string]Notice{}
	for k, s := range sc {
		if s.Early == "" {
			continue
		}
		u := p.Units[k]
		if u == nil {
			continue
		}
		who := ""
		if b := p.blockOf(k); b != nil {
			who = b.Name
		}
		want["lk-"+k] = Notice{ID: "lk-" + k, At: time.Now().Format("2006-01-02 15:04"), Date: time.Now().Format("2006-01-02"),
			Micap: u.Micap, Eq: u.Eq, Secs: "鎖定排程",
			Text: fmt.Sprintf("%s：前面的機台提前了，這台原本可提前到 %s，目前因鎖定維持 %s～%s。要一起往前請先解除鎖定，沒解除就維持原本日期。", who, md2(s.Early), md2(s.Start), md2(s.End))}
	}
	var keep []Notice
	have := map[string]bool{}
	for _, n := range p.Notices {
		if strings.HasPrefix(n.ID, "lk-") {
			w, ok := want[n.ID]
			if !ok {
				continue // 已不需要提醒（解除鎖定或日期重新對齊）
			}
			have[n.ID] = true
			if !n.Done {
				n.Text, n.Date = w.Text, w.Date
			}
		}
		keep = append(keep, n)
	}
	ids := []string{}
	for id := range want {
		if !have[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		keep = append(keep, want[id])
	}
	p.Notices = keep
}

func md2(s string) string {
	if len(s) >= 10 {
		return s[5:7] + "/" + s[8:10]
	}
	return s
}
