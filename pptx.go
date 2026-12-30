package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// 前端組好的版面（deck）→ .pptx（只用標準函式庫手寫 OOXML）
type dCell struct {
	T     string  `json:"t"`
	Fill  string  `json:"fill"`
	Color string  `json:"color"`
	Align string  `json:"align"`
	Bold  bool    `json:"bold"`
	Size  float64 `json:"size"`
}

type dShape struct {
	Type  string    `json:"type"`
	T     string    `json:"t"`
	X     float64   `json:"x"`
	Y     float64   `json:"y"`
	W     float64   `json:"w"`
	H     float64   `json:"h"`
	Size  float64   `json:"size"`
	Bold  bool      `json:"bold"`
	Color string    `json:"color"`
	Fill  string    `json:"fill"`
	Align string    `json:"align"`
	Lines []string  `json:"lines"`
	Cols  []float64 `json:"cols"`
	RowH  float64   `json:"rowH"`
	HeadH float64   `json:"headH"`
	Head  []dCell   `json:"head"`
	Rows  [][]dCell `json:"rows"`
}

type dSlide struct {
	Shapes []dShape `json:"shapes"`
}

type deck struct {
	W      float64  `json:"w"`
	H      float64  `json:"h"`
	Slides []dSlide `json:"slides"`
}

func emu(in float64) int { return int(in*914400 + .5) }

func xe(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r < 32 && r != '\n' && r != '\t':
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hex6(c, def string) string {
	c = strings.TrimPrefix(strings.TrimSpace(c), "#")
	if len(c) == 6 {
		return strings.ToUpper(c)
	}
	return def
}

const fontXML = `<a:latin typeface="Microsoft JhengHei"/><a:ea typeface="Microsoft JhengHei"/><a:cs typeface="Microsoft JhengHei"/>`

func paras(text string, size float64, bold bool, color, align string, gapAfter bool) string {
	if size <= 0 {
		size = 12
	}
	al := map[string]string{"c": "ctr", "r": "r"}[align]
	if al == "" {
		al = "l"
	}
	var sb strings.Builder
	for _, ln := range strings.Split(text, "\n") {
		sb.WriteString(`<a:p><a:pPr algn="` + al + `">`)
		if gapAfter {
			sb.WriteString(`<a:spcAft><a:spcPts val="900"/></a:spcAft>`)
		}
		sb.WriteString(`</a:pPr>`)
		if ln == "" {
			sb.WriteString(fmt.Sprintf(`<a:endParaRPr lang="zh-TW" sz="%d"/></a:p>`, int(size*100)))
			continue
		}
		b := ""
		if bold {
			b = ` b="1"`
		}
		sb.WriteString(fmt.Sprintf(`<a:r><a:rPr lang="zh-TW" sz="%d"%s dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill>%s</a:rPr><a:t>%s</a:t></a:r></a:p>`,
			int(size*100), b, hex6(color, "000000"), fontXML, xe(ln)))
	}
	return sb.String()
}

func (s dShape) xml(id int) string {
	switch s.Type {
	case "table":
		w := 0.0
		for _, c := range s.Cols {
			w += c
		}
		hh := s.HeadH + s.RowH*float64(len(s.Rows))
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf(`<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="表格 %d"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr><p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr/><a:tblGrid>`,
			id, id, emu(s.X), emu(s.Y), emu(w), emu(hh)))
		for _, c := range s.Cols {
			sb.WriteString(fmt.Sprintf(`<a:gridCol w="%d"/>`, emu(c)))
		}
		sb.WriteString(`</a:tblGrid>`)
		row := func(h float64, cells []dCell) {
			sb.WriteString(fmt.Sprintf(`<a:tr h="%d">`, emu(h)))
			for _, c := range cells {
				ln := func(tag string) string {
					return `<a:` + tag + ` w="6350"><a:solidFill><a:srgbClr val="BFC4CF"/></a:solidFill></a:` + tag + `>`
				}
				body := paras(c.T, c.Size, c.Bold, c.Color, c.Align, false)
				if c.T == "" {
					body = fmt.Sprintf(`<a:p><a:endParaRPr lang="zh-TW" sz="%d"/></a:p>`, int(c.Size*100))
				}
				sb.WriteString(`<a:tc><a:txBody><a:bodyPr/><a:lstStyle/>` + body + `</a:txBody><a:tcPr marL="45720" marR="45720" marT="0" marB="0" anchor="ctr">` +
					ln("lnL") + ln("lnR") + ln("lnT") + ln("lnB") +
					`<a:solidFill><a:srgbClr val="` + hex6(c.Fill, "FFFFFF") + `"/></a:solidFill></a:tcPr></a:tc>`)
			}
			sb.WriteString(`</a:tr>`)
		}
		row(s.HeadH, s.Head)
		for _, r := range s.Rows {
			row(s.RowH, r)
		}
		sb.WriteString(`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`)
		return sb.String()
	}
	// text／rect
	fill := `<a:noFill/>`
	if s.Fill != "" {
		fill = `<a:solidFill><a:srgbClr val="` + hex6(s.Fill, "FFFFFF") + `"/></a:solidFill>`
	}
	text, gap := s.T, false
	if len(s.Lines) > 0 {
		text, gap = strings.Join(s.Lines, "\n"), true
	}
	anchor := "t"
	if s.Type == "rect" {
		anchor = "ctr"
	}
	body := paras(text, s.Size, s.Bold, s.Color, s.Align, gap)
	if text == "" {
		body = `<a:p><a:endParaRPr lang="zh-TW"/></a:p>`
	}
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name="文字 %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom>%s<a:ln><a:noFill/></a:ln></p:spPr><p:txBody><a:bodyPr wrap="square" lIns="45720" tIns="22860" rIns="45720" bIns="22860" anchor="%s"><a:noAutofit/></a:bodyPr><a:lstStyle/>%s</p:txBody></p:sp>`,
		id, id, emu(s.X), emu(s.Y), emu(s.W), emu(s.H), fill, anchor, body)
}

const nsDecl = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
const xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

const themeXML = xmlHead + `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Sched"><a:themeElements><a:clrScheme name="Sched"><a:dk1><a:srgbClr val="000000"/></a:dk1><a:lt1><a:srgbClr val="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="1B2433"/></a:dk2><a:lt2><a:srgbClr val="F6F4EF"/></a:lt2><a:accent1><a:srgbClr val="B4410A"/></a:accent1><a:accent2><a:srgbClr val="2F5D9E"/></a:accent2><a:accent3><a:srgbClr val="17806F"/></a:accent3><a:accent4><a:srgbClr val="C0220F"/></a:accent4><a:accent5><a:srgbClr val="5B6070"/></a:accent5><a:accent6><a:srgbClr val="8A3200"/></a:accent6><a:hlink><a:srgbClr val="0070C0"/></a:hlink><a:folHlink><a:srgbClr val="5B6070"/></a:folHlink></a:clrScheme><a:fontScheme name="Sched"><a:majorFont><a:latin typeface="Microsoft JhengHei"/><a:ea typeface="Microsoft JhengHei"/><a:cs typeface="Microsoft JhengHei"/></a:majorFont><a:minorFont><a:latin typeface="Microsoft JhengHei"/><a:ea typeface="Microsoft JhengHei"/><a:cs typeface="Microsoft JhengHei"/></a:minorFont></a:fontScheme><a:fmtScheme name="Sched"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst><a:lnStyleLst><a:ln w="6350"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="12700"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="19050"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst><a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst><a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`

func buildPptx(d *deck) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}
	n := len(d.Slides)
	var ct, ids, rels strings.Builder
	ct.WriteString(xmlHead + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/><Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/><Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	rels.WriteString(xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>`)
	for i := 1; i <= n; i++ {
		ct.WriteString(fmt.Sprintf(`<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, i))
		ids.WriteString(fmt.Sprintf(`<p:sldId id="%d" r:id="rId%d"/>`, 255+i, i+1))
		rels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, i+1, i))
	}
	ct.WriteString(`</Types>`)
	rels.WriteString(`</Relationships>`)
	files := [][2]string{
		{"[Content_Types].xml", ct.String()},
		{"_rels/.rels", xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>`},
		{"ppt/presentation.xml", xmlHead + `<p:presentation ` + nsDecl + `><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>` + ids.String() + `</p:sldIdLst><p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`},
		{"ppt/_rels/presentation.xml.rels", rels.String()},
		{"ppt/slideMasters/slideMaster1.xml", xmlHead + `<p:sldMaster ` + nsDecl + `><p:cSld><p:bg><p:bgPr><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill><a:effectLst/></p:bgPr></p:bg><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/><p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="../theme/theme1.xml"/></Relationships>`},
		{"ppt/slideLayouts/slideLayout1.xml", xmlHead + `<p:sldLayout ` + nsDecl + ` type="blank" preserve="1"><p:cSld name="空白"><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`},
		{"ppt/theme/theme1.xml", themeXML},
	}
	for _, f := range files {
		if err := add(f[0], f[1]); err != nil {
			return nil, err
		}
	}
	for i, s := range d.Slides {
		var sb strings.Builder
		sb.WriteString(xmlHead + `<p:sld ` + nsDecl + `><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`)
		for j, sh := range s.Shapes {
			sb.WriteString(sh.xml(j + 2))
		}
		sb.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
		if err := add(fmt.Sprintf("ppt/slides/slide%d.xml", i+1), sb.String()); err != nil {
			return nil, err
		}
		if err := add(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", i+1), xmlHead+`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func handlePptx(w http.ResponseWriter, r *http.Request) {
	var d deck
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&d); err != nil || len(d.Slides) == 0 {
		http.Error(w, "版面資料無效", 400)
		return
	}
	b, err := buildPptx(&d)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
	w.Write(b)
}
