package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// P&ID 排程：每台機台的 B/G、S/G 各一筆工作（排點＋單線圖），要在 Move In 前 N 天完成

type PidBand struct {
	Min  float64 `json:"min"`
	Days int     `json:"days"`
}

type PidTask struct {
	Key    string  `json:"key"`
	Eq     string  `json:"eq"`
	Micap  string  `json:"micap"`
	BS     string  `json:"bs"`
	Loc    string  `json:"loc"`
	Sec    string  `json:"sec"`
	Pts    float64 `json:"pts"`
	MoveIn string  `json:"moveIn"`
	Person string  `json:"person"`
	Manual bool    `json:"manual"` // 手動標記完成
	Single string  `json:"single"`
	Cad0   string  `json:"cad0"`
	Cad1   string  `json:"cad1"`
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

func (t *PidTask) done() bool { return t.Manual || t.Single == "V" }

// 匯入管控表後：新增／更新 P&ID 工作（Move In 在 30 天前以內、單線圖還沒完成的才新增）
func (p *Project) pidSync(now time.Time) {
	if p.Pid == nil {
		p.Pid = map[string]*PidTask{}
	}
	cut := now.AddDate(0, 0, -30).Format(dfmt)
	for eq, r := range p.Ctl {
		for _, bs := range []string{"BG", "SG"} {
			pts := r.BG
			if bs == "SG" {
				pts = r.SG
			}
			key := eq + "|" + bs
			t := p.Pid[key]
			if t == nil {
				if pts <= 0 || r.MoveIn == "" || r.MoveIn < cut || r.Single == "V" || r.Single == "NA" {
					continue
				}
				t = &PidTask{Key: key, Eq: eq, BS: bs}
				p.Pid[key] = t
			}
			t.Micap, t.Loc, t.Sec, t.Pts, t.MoveIn = r.Micap, r.Loc, r.Sec, pts, r.MoveIn
			t.Single, t.Cad0, t.Cad1 = r.Single, r.Cad0, r.Cad1
		}
	}
}

type PidTaskView struct {
	*PidTask
	Done     bool   `json:"done"`
	Deadline string `json:"deadline"`
	Lead     int    `json:"lead"`
	Start    string `json:"start"`
	End      string `json:"end"`
	Urgent   bool   `json:"urgent"`
}

type PidPerson struct {
	Name  string        `json:"name"`
	Tasks []PidTaskView `json:"tasks"`
}

type PidStatus struct {
	Eq     string  `json:"eq"`
	Micap  string  `json:"micap"`
	Loc    string  `json:"loc"`
	Sec    string  `json:"sec"`
	BG     float64 `json:"bg"`
	SG     float64 `json:"sg"`
	MoveIn string  `json:"moveIn"`
	Single string  `json:"single"`
	Cad0   string  `json:"cad0"`
	Cad1   string  `json:"cad1"`
	Done   bool    `json:"done"` // P&ID 都完成了（單線圖 V／NA，或這台所有工作手動完成）
}

func (p *Project) pidDeadline(t *PidTask) string {
	d, err := time.Parse(dfmt, t.MoveIn)
	if err != nil {
		return ""
	}
	return d.AddDate(0, 0, -p.Config.pidLead(t.Pts)).Format(dfmt)
}

func (p *Project) pidView(now time.Time) map[string]interface{} {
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
		a, b := p.pidDeadline(all[i]), p.pidDeadline(all[j])
		if a != b {
			return a < b
		}
		return all[i].Key < all[j].Key
	})
	mk := func(t *PidTask) PidTaskView {
		return PidTaskView{PidTask: t, Done: t.done(), Deadline: p.pidDeadline(t), Lead: p.Config.pidLead(t.Pts)}
	}
	people := []PidPerson{}
	idx := map[string]int{}
	for _, n := range p.PidPeople {
		idx[n] = len(people)
		people = append(people, PidPerson{Name: n, Tasks: []PidTaskView{}})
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
				v.Urgent = v.Deadline != "" && v.End > v.Deadline
				people[i].Tasks = append(people[i].Tasks, v)
			} else {
				v.Urgent = v.Deadline != "" && v.Deadline <= today
				pool = append(pool, v)
			}
			if v.Urgent {
				urgent++
			}
		} else if i, ok := idx[t.Person]; ok && t.Person != "" {
			people[i].Tasks = append(people[i].Tasks, v)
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
		st = append(st, PidStatus{Eq: r.Eq, Micap: r.Micap, Loc: r.Loc, Sec: r.Sec, BG: r.BG, SG: r.SG, MoveIn: r.MoveIn, Single: r.Single, Cad0: r.Cad0, Cad1: r.Cad1, Done: d})
	}
	sort.Slice(st, func(i, j int) bool {
		if st[i].MoveIn != st[j].MoveIn {
			return st[i].MoveIn > st[j].MoveIn
		}
		return st[i].Eq < st[j].Eq
	})
	bands := p.Config.pidBands()
	return map[string]interface{}{"people": people, "pool": pool, "list": list, "status": st, "urgent": urgent, "bands": bands, "per": per}
}

func pidOp(o op) error {
	if proj.Pid == nil {
		proj.Pid = map[string]*PidTask{}
	}
	switch o.Op {
	case "pidAssign":
		t := proj.Pid[o.Key]
		if t == nil {
			return fmt.Errorf("找不到這筆工作")
		}
		if o.Name != "" {
			ok := false
			for _, n := range proj.PidPeople {
				ok = ok || n == o.Name
			}
			if !ok {
				return fmt.Errorf("找不到這個人")
			}
		}
		t.Person = o.Name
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
	case "pidDelPerson":
		var np []string
		for _, x := range proj.PidPeople {
			if x != o.Name {
				np = append(np, x)
			}
		}
		proj.PidPeople = np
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
			a, b := proj.pidDeadline(ts[i]), proj.pidDeadline(ts[j])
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
				if best == "" || cur[n].Before(cur[best]) {
					best = n
				}
			}
			t.Person = best
			cur[best] = addWork(nextWork(cur[best], hol), per, hol).AddDate(0, 0, 1)
		}
	}
	return nil
}
