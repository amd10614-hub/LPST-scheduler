package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 「切給別家」清單：不是我們家做的機台
type CutRow struct {
	Eq      string `json:"eq"`
	BS      string `json:"bs"`
	Micap   string `json:"micap"`
	Area    string `json:"area"`
	Pts     string `json:"pts"`
	Src     string `json:"src"`  // 來源／原因
	Note    string `json:"note"` // CAD 管控表備註
	Drawer  string `json:"drawer"`
	Restore string `json:"restore"` // unit＝竣工圖刪除｜pid＝P&ID 刪除｜空白＝來自 CAD 管控表（不能在這裡還原）
}

var reCutTo = regexp.MustCompile(`切給|切到|切出`)

func areaOfEq(eq, fb string) string {
	switch pidZoneSec(eq, fb) {
	case "A12":
		return "A1A2"
	case "A3":
		return "A3／A3M2"
	}
	return fb
}

func (p *Project) cutList() []CutRow {
	out := []CutRow{}
	seen := map[string]bool{}
	for _, eq := range p.Removed {
		r := CutRow{Eq: eq, Src: "手動刪除（竣工圖）", Restore: "unit"}
		if ru, ok := p.RemovedUnits[eq]; ok {
			r.Micap = ru.Unit.Micap
			r.Area = areaOfEq(eq, map[string]string{"A12": "A1A2", "A3": "A3／A3M2"}[ru.Sec])
			var ps []string
			for _, x := range ru.Unit.Rows {
				ps = append(ps, fmt.Sprintf("%s %g", x.BS, x.Pts))
			}
			r.Pts = strings.Join(ps, "　")
		} else {
			r.Area = areaOfEq(eq, "")
		}
		out = append(out, r)
		seen["u"+eq] = true
	}
	for _, eq := range p.PidRemoved {
		r := CutRow{Eq: eq, Src: "手動刪除（P&ID）", Restore: "pid", Area: areaOfEq(eq, "")}
		if c, ok := p.Ctl[eq]; ok {
			r.Micap = c.Micap
		}
		for _, c := range p.PidCad {
			if c.Eq == eq {
				if r.Micap == "" {
					r.Micap = c.Micap
				}
				r.Note = c.Note
				break
			}
		}
		out = append(out, r)
	}
	cs := []*PidCad{}
	for _, c := range p.PidCad {
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].Eq != cs[j].Eq {
			return cs[i].Eq < cs[j].Eq
		}
		return cs[i].BS < cs[j].BS
	})
	for _, c := range cs {
		if p.PidBack[c.Eq+"|"+c.BS] || p.ctlOurs(c.Eq, c.BS) {
			continue
		}
		src := ""
		if c.Status == "已取消" {
			src = "CAD 管控表：已取消"
		} else if reCutTo.MatchString(c.Note) {
			src = "CAD 備註提到切給別家（狀態：" + c.Status + "）"
		}
		if src == "" {
			continue
		}
		pts := c.PtsTxt
		if c.Pts > 0 {
			pts = fmt.Sprintf("%g", c.Pts)
		}
		out = append(out, CutRow{Eq: c.Eq, BS: c.BS, Micap: c.Micap, Area: areaOfEq(c.Eq, c.Plant), Pts: pts, Src: src, Note: c.Note, Drawer: c.Drawer})
	}
	return out
}
