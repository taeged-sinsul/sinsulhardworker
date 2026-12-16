package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	sstPart        = "xl/sharedStrings.xml"
	sstContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"
	sstRelType     = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings"
	mainNS         = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
)

// SanitizeOptions strips metadata that can leak private context.
type SanitizeOptions struct {
	StripWebExtensions bool `json:"stripWebExtensions"` // drop xl/webextensions/* and their references
	StripAbsPath       bool `json:"stripAbsPath"`       // drop x15ac:absPath (author's local folder)
	ResetSelection     bool `json:"resetSelection"`     // selection -> A1 on the report sheet
	ClearDocProps      bool `json:"clearDocProps"`      // blank creator/lastModifiedBy/company/manager
}

// DefaultSanitize enables every sanitizer.
func DefaultSanitize() SanitizeOptions {
	return SanitizeOptions{StripWebExtensions: true, StripAbsPath: true, ResetSelection: true, ClearDocProps: true}
}

// CompactStats describes the sharedStrings rebuild.
type CompactStats struct {
	Before       int // unique strings in the stage-1 table
	After        int // unique strings written
	References   int // count attribute (t="s" cells across all sheets)
	Dropped      int // superseded / unreferenced strings removed
	SheetsEdited []string
}

type zipPkg struct {
	files  []*zip.File
	byName map[string]*zip.File
}

func openZip(data []byte) (*zipPkg, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	p := &zipPkg{files: zr.File, byName: map[string]*zip.File{}}
	for _, f := range zr.File {
		p.byName[f.Name] = f
	}
	return p, nil
}

func (p *zipPkg) read(name string) ([]byte, bool, error) {
	f, ok := p.byName[name]
	if !ok {
		return nil, false, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, true, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	return b, true, err
}

// sheetPart resolves a sheet name to its package part via workbook rels.
func sheetPart(p *zipPkg, sheet string) (string, error) {
	wb, ok, err := p.read("xl/workbook.xml")
	if err != nil || !ok {
		return "", fmt.Errorf("xlsx: workbook.xml missing: %v", err)
	}
	var w struct {
		Sheets []struct {
			Name string     `xml:"name,attr"`
			Attr []xml.Attr `xml:",any,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(wb, &w); err != nil {
		return "", err
	}
	rid := ""
	for _, s := range w.Sheets {
		if s.Name == sheet {
			for _, a := range s.Attr {
				if a.Name.Local == "id" {
					rid = a.Value
				}
			}
		}
	}
	if rid == "" {
		return "", fmt.Errorf("xlsx: sheet %q not found in workbook", sheet)
	}
	rels, ok, err := p.read("xl/_rels/workbook.xml.rels")
	if err != nil || !ok {
		return "", fmt.Errorf("xlsx: workbook rels missing: %v", err)
	}
	var r struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(rels, &r); err != nil {
		return "", err
	}
	for _, rel := range r.Rel {
		if rel.ID == rid {
			t := rel.Target
			if strings.HasPrefix(t, "/") {
				return strings.TrimPrefix(t, "/"), nil
			}
			return path.Clean(path.Join("xl", t)), nil
		}
	}
	return "", fmt.Errorf("xlsx: relationship %s not found", rid)
}

// sstItems returns the raw <si>…</si> bytes and the root start tag.
func sstItems(data []byte) (items [][]byte, root string, err error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	start := int64(-1)
	for {
		off := d.InputOffset()
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 1 {
				root = string(data[off:d.InputOffset()])
				if strings.HasSuffix(root, "/>") { // empty <sst/>
					root = strings.TrimSuffix(root, "/>") + ">"
					depth--
				}
			}
			if depth == 2 && t.Name.Local == "si" {
				start = off
			}
		case xml.EndElement:
			if depth == 2 && t.Name.Local == "si" && start >= 0 {
				items = append(items, append([]byte(nil), data[start:d.InputOffset()]...))
				start = -1
			}
			depth--
		}
	}
	return items, root, nil
}

type strRef struct {
	start, end int64 // byte span of the <v> text
	idx        int
}

// sheetStringRefs locates every <c t="s"><v>N</v></c> value span.
func sheetStringRefs(data []byte) ([]strRef, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	var refs []strRef
	inS, inV := false, false
	var vStart int64
	for {
		off := d.InputOffset()
		tok, err := d.RawToken()
		if err == io.EOF {
			return refs, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "c":
				inS = false
				for _, a := range t.Attr {
					if a.Name.Local == "t" && a.Value == "s" {
						inS = true
					}
				}
			case "v":
				if inS {
					inV, vStart = true, d.InputOffset()
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				if inV {
					raw := strings.TrimSpace(string(data[vStart:off]))
					n, err := strconv.Atoi(raw)
					if err != nil {
						return nil, fmt.Errorf("xlsx: bad shared string index %q", raw)
					}
					refs = append(refs, strRef{vStart, off, n})
					inV = false
				}
			case "c":
				inS = false
			}
		}
	}
}

func spliceRefs(data []byte, refs []strRef, remap map[int]int) ([]byte, bool) {
	changed := false
	for _, r := range refs {
		if remap[r.idx] != r.idx || strings.TrimSpace(string(data[r.start:r.end])) != string(data[r.start:r.end]) {
			changed = true
			break
		}
	}
	if !changed {
		return data, false
	}
	var b bytes.Buffer
	last := int64(0)
	for _, r := range refs {
		b.Write(data[last:r.start])
		b.WriteString(strconv.Itoa(remap[r.idx]))
		last = r.end
	}
	b.Write(data[last:])
	return b.Bytes(), true
}

var (
	reCountAttr   = regexp.MustCompile(`\s(count|uniqueCount)="[^"]*"`)
	reWebExtOvr   = regexp.MustCompile(`<Override[^>]*PartName="/xl/webextensions/[^"]*"[^>]*/>`)
	reWebExtRel   = regexp.MustCompile(`<Relationship[^>]*Target="[^"]*webextensions/[^"]*"[^>]*/>`)
	reAltContent  = regexp.MustCompile(`(?s)<mc:AlternateContent\b.*?</mc:AlternateContent>`)
	reAbsPath     = regexp.MustCompile(`<x15ac:absPath\b[^>]*/>`)
	reSelection   = regexp.MustCompile(`<selection\b[^>]*/>`)
	rePaneAttr    = regexp.MustCompile(`\spane="[^"]*"`)
	reCalcPr      = regexp.MustCompile(`<calcPr\b[^>]*?(/?)>`)
	reFullCalc    = regexp.MustCompile(`\sfullCalcOnLoad="[^"]*"`)
	reStyleAttr   = regexp.MustCompile(`<c\b[^>]*\ss="(\d+)"`)
	reCellXfs     = regexp.MustCompile(`<cellXfs\b[^>]*\bcount="(\d+)"`)
	reCellXfsOpen = regexp.MustCompile(`(?s)<cellXfs\b.*?</cellXfs>`)
	reXf          = regexp.MustCompile(`<xf\b`)
	docPropTags   = []string{"dc:creator", "cp:lastModifiedBy", "Company", "Manager"}
)

func setFullCalcOnLoad(wb []byte) []byte {
	s := string(wb)
	if loc := reCalcPr.FindStringIndex(s); loc != nil {
		tag := s[loc[0]:loc[1]]
		tag = reFullCalc.ReplaceAllString(tag, "")
		tag = strings.Replace(tag, "<calcPr", `<calcPr fullCalcOnLoad="1"`, 1)
		return []byte(s[:loc[0]] + tag + s[loc[1]:])
	}
	// calcPr must precede these siblings (CT_Workbook sequence).
	for _, next := range []string{"<oleSize", "<customWorkbookViews", "<pivotCaches", "<smartTagPr", "<smartTagTypes", "<webPublishing", "<fileRecoveryPr", "<webPublishObjects", "<extLst", "</workbook>"} {
		if i := strings.Index(s, next); i >= 0 {
			return []byte(s[:i] + `<calcPr fullCalcOnLoad="1"/>` + s[i:])
		}
	}
	return wb
}

func clearDocProps(b []byte) []byte {
	s := string(b)
	for _, tag := range docPropTags {
		re := regexp.MustCompile(`(?s)(<` + regexp.QuoteMeta(tag) + `\b[^>]*>).*?(</` + regexp.QuoteMeta(tag) + `>)`)
		s = re.ReplaceAllString(s, "${1}${2}")
	}
	return []byte(s)
}

func cellXfsCount(styles []byte) int {
	if m := reCellXfs.FindSubmatch(styles); m != nil {
		n, _ := strconv.Atoi(string(m[1]))
		return n
	}
	if blk := reCellXfsOpen.Find(styles); blk != nil {
		return len(reXf.FindAll(blk, -1))
	}
	return -1
}

// rebuild performs stage 2: it starts from the ORIGINAL template package,
// copies every untouched entry byte-for-byte (raw compressed data), swaps in
// the stage-1 report sheet, rebuilds a compacted sharedStrings.xml containing
// only referenced strings (with exact count/uniqueCount), remaps string
// indices in any sheet whose indices shift, and applies sanitizers.
func rebuild(original, patched []byte, sheet string, san SanitizeOptions, fullCalc bool) ([]byte, CompactStats, error) {
	var st CompactStats
	orig, err := openZip(original)
	if err != nil {
		return nil, st, fmt.Errorf("xlsx: template zip: %w", err)
	}
	pat, err := openZip(patched)
	if err != nil {
		return nil, st, fmt.Errorf("xlsx: stage-1 zip: %w", err)
	}
	target, err := sheetPart(orig, sheet)
	if err != nil {
		return nil, st, err
	}
	newSheet, ok, err := pat.read(target)
	if err != nil || !ok {
		return nil, st, fmt.Errorf("xlsx: stage-1 sheet %s missing: %v", target, err)
	}

	// Guard: the patched sheet may only reference styles that exist in the
	// original styles.xml (stage 2 keeps the original styles part).
	if styles, ok, _ := orig.read("xl/styles.xml"); ok {
		if n := cellXfsCount(styles); n >= 0 {
			for _, m := range reStyleAttr.FindAllSubmatch(newSheet, -1) {
				if id, _ := strconv.Atoi(string(m[1])); id >= n {
					return nil, st, fmt.Errorf("xlsx: stage 1 introduced style %d beyond template's %d cell formats", id, n)
				}
			}
		}
	}

	// Shared strings from stage 1 (a superset of the template's table).
	var items [][]byte
	root := `<sst xmlns="` + mainNS + `">`
	if sst, ok, err := pat.read(sstPart); err != nil {
		return nil, st, err
	} else if ok {
		if items, root, err = sstItems(sst); err != nil {
			return nil, st, fmt.Errorf("xlsx: parse sharedStrings: %w", err)
		}
	}
	if osst, ok, _ := orig.read(sstPart); ok {
		if _, oroot, err := sstItems(osst); err == nil && oroot != "" {
			root = oroot // keep the template's namespace declarations
		}
	}
	st.Before = len(items)

	// Collect worksheet contents: the stage-1 target plus original others.
	sheets := map[string][]byte{}
	for _, f := range orig.files {
		if strings.HasPrefix(f.Name, "xl/worksheets/") && strings.HasSuffix(f.Name, ".xml") && !strings.Contains(f.Name, "_rels") {
			if f.Name == target {
				sheets[f.Name] = newSheet
				continue
			}
			b, _, err := orig.read(f.Name)
			if err != nil {
				return nil, st, err
			}
			sheets[f.Name] = b
		}
	}
	refs := map[string][]strRef{}
	used := map[int]bool{}
	for name, b := range sheets {
		r, err := sheetStringRefs(b)
		if err != nil {
			return nil, st, fmt.Errorf("xlsx: %s: %w", name, err)
		}
		for _, x := range r {
			if x.idx < 0 || x.idx >= len(items) {
				return nil, st, fmt.Errorf("xlsx: %s references missing shared string %d", name, x.idx)
			}
			used[x.idx] = true
		}
		refs[name] = r
		st.References += len(r)
	}
	order := make([]int, 0, len(used))
	for i := range used {
		order = append(order, i)
	}
	sort.Ints(order)
	remap := map[int]int{}
	dedupe := map[string]int{}
	var kept [][]byte
	for _, old := range order {
		key := string(items[old])
		if n, ok := dedupe[key]; ok {
			remap[old] = n
			continue
		}
		remap[old] = len(kept)
		dedupe[key] = len(kept)
		kept = append(kept, items[old])
	}
	st.After, st.Dropped = len(kept), len(items)-len(kept)

	replace := map[string][]byte{}
	names := make([]string, 0, len(sheets))
	for n := range sheets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		b, changed := spliceRefs(sheets[name], refs[name], remap)
		if name == target {
			if san.ResetSelection {
				b = reSelection.ReplaceAllFunc(b, func(m []byte) []byte {
					pane := rePaneAttr.Find(m)
					return []byte(`<selection` + string(pane) + ` activeCell="A1" sqref="A1"/>`)
				})
			}
			replace[name] = b
			st.SheetsEdited = append(st.SheetsEdited, name)
		} else if changed {
			replace[name] = b
			st.SheetsEdited = append(st.SheetsEdited, name)
		}
	}

	var sst bytes.Buffer
	sst.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	root = reCountAttr.ReplaceAllString(root, "")
	root = strings.TrimSuffix(root, ">") + fmt.Sprintf(` count="%d" uniqueCount="%d">`, st.References, len(kept))
	sst.WriteString(root)
	for _, it := range kept {
		sst.Write(it)
	}
	sst.WriteString(`</sst>`)
	_, hadSST := orig.byName[sstPart]
	needSST := len(kept) > 0 || hadSST
	if needSST {
		replace[sstPart] = sst.Bytes()
	}

	drop := map[string]bool{}
	edit := func(name string, fn func([]byte) []byte) error {
		b, ok := replace[name]
		if !ok {
			var err error
			if b, ok, err = orig.read(name); err != nil || !ok {
				return err
			}
		}
		replace[name] = fn(b)
		return nil
	}
	if needSST && !hadSST {
		if err := edit("[Content_Types].xml", func(b []byte) []byte {
			return bytes.Replace(b, []byte("</Types>"), []byte(`<Override PartName="/xl/sharedStrings.xml" ContentType="`+sstContentType+`"/></Types>`), 1)
		}); err != nil {
			return nil, st, err
		}
		if err := edit("xl/_rels/workbook.xml.rels", func(b []byte) []byte {
			id := "rIdSst1"
			for i := 2; bytes.Contains(b, []byte(`Id="`+id+`"`)); i++ {
				id = fmt.Sprintf("rIdSst%d", i)
			}
			return bytes.Replace(b, []byte("</Relationships>"), []byte(`<Relationship Id="`+id+`" Type="`+sstRelType+`" Target="sharedStrings.xml"/></Relationships>`), 1)
		}); err != nil {
			return nil, st, err
		}
	}
	if san.StripWebExtensions {
		for _, f := range orig.files {
			if strings.HasPrefix(f.Name, "xl/webextensions/") {
				drop[f.Name] = true
			}
		}
		if err := edit("[Content_Types].xml", func(b []byte) []byte { return reWebExtOvr.ReplaceAll(b, nil) }); err != nil {
			return nil, st, err
		}
		if err := edit("_rels/.rels", func(b []byte) []byte { return reWebExtRel.ReplaceAll(b, nil) }); err != nil {
			return nil, st, err
		}
	}
	if san.StripAbsPath || fullCalc {
		if err := edit("xl/workbook.xml", func(b []byte) []byte {
			if san.StripAbsPath {
				b = reAltContent.ReplaceAllFunc(b, func(m []byte) []byte {
					if bytes.Contains(m, []byte("absPath")) {
						return nil
					}
					return m
				})
				b = reAbsPath.ReplaceAll(b, nil)
			}
			if fullCalc {
				b = setFullCalcOnLoad(b)
			}
			return b
		}); err != nil {
			return nil, st, err
		}
	}
	if san.ClearDocProps {
		for _, p := range []string{"docProps/core.xml", "docProps/app.xml"} {
			if err := edit(p, clearDocProps); err != nil {
				return nil, st, err
			}
		}
	}

	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	written := map[string]bool{}
	for _, f := range orig.files {
		if drop[f.Name] {
			continue
		}
		written[f.Name] = true
		if b, ok := replace[f.Name]; ok {
			hdr := f.FileHeader
			hdr.Method = zip.Deflate
			hdr.CompressedSize64, hdr.UncompressedSize64, hdr.CRC32 = 0, 0, 0
			hdr.Extra = nil
			w, err := zw.CreateHeader(&hdr)
			if err != nil {
				return nil, st, err
			}
			if _, err := w.Write(b); err != nil {
				return nil, st, err
			}
			continue
		}
		if err := zw.Copy(f); err != nil {
			return nil, st, err
		}
	}
	if b, ok := replace[sstPart]; ok && !written[sstPart] {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: sstPart, Method: zip.Deflate})
		if err != nil {
			return nil, st, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, st, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, st, err
	}
	return out.Bytes(), st, nil
}

// SharedStringStats reports how many shared strings an .xlsx holds and how
// many are not referenced by any worksheet (superseded text that could leak).
func SharedStringStats(xlsx []byte) (total, unreferenced int, err error) {
	p, err := openZip(xlsx)
	if err != nil {
		return 0, 0, err
	}
	sst, ok, err := p.read(sstPart)
	if err != nil || !ok {
		return 0, 0, err
	}
	items, _, err := sstItems(sst)
	if err != nil {
		return 0, 0, err
	}
	used := map[int]bool{}
	for _, f := range p.files {
		if strings.HasPrefix(f.Name, "xl/worksheets/") && strings.HasSuffix(f.Name, ".xml") {
			b, _, err := p.read(f.Name)
			if err != nil {
				return 0, 0, err
			}
			refs, err := sheetStringRefs(b)
			if err != nil {
				return 0, 0, err
			}
			for _, r := range refs {
				used[r.idx] = true
			}
		}
	}
	return len(items), len(items) - len(used), nil
}
