package ui

import (
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"

	"sinsulhardworker/internal/inputfmt"
	platform "sinsulhardworker/internal/platform/windows"
)

// Layout is authored for the default restored client area (refW x refH DIP)
// and adapts to other sizes: columns share extra width, controls keep their
// distance to the edges of their column, and lists, text areas and cards that
// cross the page's stretch line absorb extra height.
const (
	refW, refH   = 1164, 700
	sidebarW     = 220
	contentL     = 248
	contentR     = 1136
	footerH      = 30
	navTop, navH = 90, 50
	fieldH       = 34
)

// Spacing tokens in DIP.
const (
	cardPad        = 20          // inner padding of a card
	rowStep        = 46          // distance between form rows
	validationStep = fieldH + 24 // reserve a caption below validated inputs
	cardGap        = 16          // vertical gap between cards
	actionBarH     = 56          // sticky action bar above the footer
	dotX, dotTextX = 12, 22      // status dot centre and its text, from the left edge of a chip, pill or footer
)

type rect struct{ x, y, w, h int }
type span struct{ a, b int }

type anchor uint8

const (
	anchorAuto   anchor = iota
	anchorFill          // keep both distances to the box edges
	anchorLeft          // fixed width, keep the distance to the left edge
	anchorRight         // fixed width, keep the distance to the right edge
	anchorProp          // scale with the columns
	anchorCenter        // fixed width, stay centred in the box
	anchorInner         // share the width of the box, which keeps its distances to the column edges
)

// item is anything placed on a page.
type item struct {
	rect
	group     int
	anchor    anchor
	box       span // reference box for anchoring; zero means the column
	stretchy  bool // may grow taller
	fixedW    bool
	visibleIf func() bool // extra condition to be shown, besides the group
}

type artKind uint8

const (
	artText artKind = iota
	artCard
	artLine
	artNote  // wrapped caption
	artBar   // sticky action bar with a top hairline
	artPill  // toned status pill
	artSteps // workflow stepper: done ✓ green, active blue, later muted
	artPairs // key-value rows that skip empty values
)

type decoration struct {
	item
	kind   artKind
	text   string
	textFn func() string
	tone   tone
	toneFn func() tone
	font   fontSpec
	fg     int
	fgFn   func() int // overrides fg, e.g. a toned save caption
	flags  co.DT
	labels []string           // stepper labels
	step   func() int         // active stepper step from 1; past the end means all done
	pairs  func() [][2]string // key-value rows
}

type ctlKind uint8

const (
	ctlSecondary ctlKind = iota
	ctlPrimary
	ctlDanger
	ctlGhost // borderless text button
	ctlInfo  // blue info pill button, e.g. resuming a draft
	ctlTab
	ctlEdit
	ctlList
	ctlCombo
	ctlCheck
	ctlStatic
)

type control struct {
	calendar *flowMonthGrid
	win.HWND
	item
	kind          ctlKind
	click, change func()
	columns       []int
	icon          bool   // button text is a Segoe icon glyph
	selected      bool   // active tab
	hot           bool   // mouse over an owner-drawn button
	multiline     bool   // multi-line edit
	bare          bool   // no input frame, the surrounding card is the frame
	readonly      bool   // grey input
	scroll        bool   // vertical scroll bar shown
	empty         string // list placeholder
	imageList     uintptr
	imageDpi      int
	secret        *secretField
	invalid       bool   // failed validation: red frame
	invalidText   string // inline error caption below an invalid input
	dirty         bool   // tab with unsaved edits: amber dot
	tone          tone   // text tone of a static
	bg            int    // background of a static; 0 is white
	chip          bool   // static drawn as a toned pill sized to its text
	chipW         int    // painted chip width in DIP
	tip           bool   // registered with the tooltip window
	tipReal       bool   // the tooltip shows real, e.g. a full template path
	submit        func() // Enter in a single-line edit, Ctrl+Enter in any control
	// Date and time edits: format rewrites text as it is typed, keeping the
	// caret; normalize turns a complete entry into its canonical form; sep is
	// the separator that Backspace and Delete step over.
	format              func(text string, caret int) (string, int, bool)
	normalize           func(string) (string, bool)
	sep                 rune
	setting, formatting bool // the program is changing the text
	pasting             bool // validate the whole paste before masking
	// A display edit shows display(real) and returns real from text, e.g. a
	// short template label for a full path.
	display    func(string) string
	real       string
	cueText    string // placeholder painted inside an empty multi-line edit
	busyFn     func() bool
	ncols      int                            // list columns
	columnTone []int                          // list text color per column; 0 is the default
	rowTint    func(row int) bool             // list rows painted with a pale accent tint
	cellInk    func(row, col int) (int, bool) // list cell color (0: default) and bold
}

type page struct {
	*app
	controls        []*control
	art             []decoration
	group           int
	active          int
	refresh         func()
	linkBusy        bool
	finished        func()
	pbLoggedIn      bool
	notice          *control
	refreshSettings func()
	selectGroup     func(int)
	form            func() settingsForm // settings form values
	saveForm        func() bool         // saves the settings form
	cols            []span
	groupStretch    map[int]int
	yb              int    // stretch line
	anchor          anchor // override for items created next
	box             span   // override for items created next
	visibleIf       func() bool
	onEdit          func(*control) // any input of the page changed
	stamp           func() string  // painted after the notice chip
	ready           bool           // the page is fully built
}

func (p *page) columns() []span {
	if len(p.cols) == 0 {
		return []span{{contentL, contentR}}
	}
	return p.cols
}

func (p *page) column(x int) span {
	for _, c := range p.columns() {
		if x >= c.a && x <= c.b {
			return c
		}
	}
	return span{contentL, contentR}
}

func (p *page) newItem(r rect, fixedW, stretchy bool) item {
	it := item{rect: r, group: p.group, anchor: p.anchor, box: p.box, fixedW: fixedW, stretchy: stretchy, visibleIf: p.visibleIf}
	if it.anchor == anchorAuto {
		it.anchor = anchorFill
		if fixedW {
			it.anchor = anchorLeft
		}
	}
	return it
}

// fitDPI keeps fixed-width controls and text in proportion on work areas
// smaller than the restored window. The last 20 DIP of height can come
// from the stretchable rows alone. Popups retain their own monitor DPI.
func (a *app) fitDPI() int {
	r, _ := a.main.GetClientRect()
	return max(1, min(a.main.GetDpiForWindow(), int(r.Right)*96/refW, int(r.Bottom)*96/(refH-20)))
}

func (a *app) mainDPI() int {
	if a.layoutDPI > 0 {
		return a.layoutDPI
	}
	return a.main.GetDpiForWindow()
}

// clientDIP is the main client area in DIP.
func (a *app) clientDIP() (int, int, int) {
	area, _ := a.main.GetClientRect()
	dpi := a.mainDPI()
	return int(area.Right) * 96 / dpi, int(area.Bottom) * 96 / dpi, dpi
}

// mapX maps a reference x coordinate to the current width.
func (p *page) mapX(width int) func(int) int {
	cols := p.columns()
	extra := width - refW
	total := 0
	for _, c := range cols {
		total += c.b - c.a
	}
	grow := make([]int, len(cols))
	left := extra
	for i, c := range cols {
		grow[i] = extra * (c.b - c.a) / total
		left -= grow[i]
	}
	grow[len(grow)-1] += left
	return func(x int) int {
		shift := 0
		for i, c := range cols {
			if x <= c.a {
				return x + shift
			}
			if x < c.b {
				return x + shift + (x-c.a)*grow[i]/(c.b-c.a)
			}
			shift += grow[i]
		}
		return x + shift
	}
}

// locate returns the current DIP rectangle of an item.
func (p *page) locate(it item) rect {
	width, height, _ := p.clientDIP()
	r := it.rect
	m := p.mapX(width)
	box := it.box
	if box == (span{}) {
		box = p.column(r.x + r.w/2)
	}
	A, B := m(box.a), m(box.b)
	// Give the month grid roughly four fifths of any additional width.
	if it.group == 1 && p.pages[flowTab] == p && width > refW {
		bonus := (width - refW) / 5
		switch box {
		case span{248, 788}:
			B += bonus
		case span{804, 1136}:
			A += bonus
		}
	}
	switch it.anchor {
	case anchorCenter:
		r.x = (A + B - r.w) / 2
	case anchorProp:
		x0 := m(r.x)
		if !it.fixedW {
			r.w = m(r.x+r.w) - x0
		}
		r.x = x0
	case anchorInner:
		// The box edges line up with anchorFill items of the same column.
		col := p.column((box.a + box.b) / 2)
		left := m(col.a) + box.a - col.a
		size := m(col.b) - (col.b - box.b) - left
		x0 := left + (r.x-box.a)*size/(box.b-box.a)
		r.w = left + (r.x+r.w-box.a)*size/(box.b-box.a) - x0
		r.x = x0
	case anchorLeft:
		r.x = A + r.x - box.a
	case anchorRight:
		r.x = B - (box.b - r.x)
	default:
		x0, x1 := A+r.x-box.a, B-(box.b-r.x-r.w)
		r.x, r.w = x0, max(x1-x0, 0)
	}
	yb := p.yb
	if line := p.groupStretch[it.group]; line > 0 {
		yb = line
	}
	if yb == 0 {
		yb = 600
	}
	if height >= refH-20 {
		d := height - refH
		switch {
		case r.y >= yb || (!it.stretchy && r.y+r.h > yb):
			r.y += d
		case r.y+r.h > yb:
			r.h += d
		}
	} else if r.y > 60 {
		bottom := r.y + r.h
		r.y = r.y * height / refH
		if it.stretchy {
			r.h = max(bottom*height/refH-r.y, 0)
		}
	}
	return r
}

func (a *app) px(n int) int32 { return platform.Scale(int32(n), a.mainDPI()) }

func (p *page) layout() {
	_, _, dpi := p.clientDIP()
	for _, c := range p.controls {
		p.place(c, dpi)
	}
}

// textWidth is the width of s in the body font, in DIP.
func (a *app) textWidth(s string) int {
	if s == "" || a.font == 0 {
		return 0
	}
	dc, err := a.main.GetDC()
	if err != nil {
		return 0
	}
	defer a.main.ReleaseDC(dc)
	old, err := dc.SelectObjectFont(a.font)
	if err != nil {
		return 0
	}
	defer dc.SelectObjectFont(old)
	size, err := dc.GetTextExtentPoint32(s)
	if err != nil {
		return 0
	}
	dpi := a.mainDPI()
	return (int(size.Cx)*96 + dpi - 1) / dpi
}

// place moves one control to its current position.
func (p *page) place(c *control, dpi int) {
	px := func(n int) int32 { return platform.Scale(int32(n), dpi) }
	r := p.locate(c.item)
	x, y, w, h := px(r.x), px(r.y), px(r.x+r.w)-px(r.x), px(r.y+r.h)-px(r.y)
	switch {
	case c.kind == ctlEdit && c.bare:
	case c.kind == ctlEdit && c.multiline:
		x, y, w, h = x+2, y+2, w-4, h-4
	case c.kind == ctlEdit:
		line := p.lineH + 2
		x, w = x+1, w-2
		y, h = y+(h-line)/2, line
	case c.kind == ctlList:
		x, y, w, h = x+1, y+1, w-2, h-2
	case c.chip:
		// The pill frame and dot are painted by the window; the static
		// holds the text inside it.
		// Dot centre at 12 DIP and text at 22 DIP, as in pills and the footer.
		c.chipW = min(p.textWidth(c.text())+dotTextX+12, r.w)
		x, y, w, h = x+px(dotTextX), y+px(4), px(r.x+c.chipW-12)-px(r.x+dotTextX), h-px(8)
	}
	c.MoveWindow(win.POINT{X: x, Y: y}, win.SIZE{Cx: max(w, 1), Cy: max(h, 1)}, true)
	font := p.font
	if c.icon && c.kind == ctlStatic {
		if f := p.fontFor(fontGlyph, dpi); f != 0 {
			font = f
		}
	}
	send(c.HWND, co.WM_SETFONT, uintptr(font), 1)
	switch c.kind {
	case ctlEdit:
		if c.multiline {
			c.formatRect(dpi)
			c.syncScroll(p.lineH, dpi)
		} else {
			m := uintptr(px(8) - 1)
			send(c.HWND, co.EM_SETMARGINS, 3, m|m<<16)
		}
	case ctlCombo:
		// Match the selection field to the input height.
		send(c.HWND, co.CB_SETITEMHEIGHT, ^uintptr(0), uintptr(h-px(6)))
		send(c.HWND, co.CB_SETITEMHEIGHT, 0, uintptr(px(28)))
	case ctlList:
		c.rowHeight(dpi)
		for i, width := range c.columns {
			if width != 0 {
				send(c.HWND, co.LVM_SETCOLUMNWIDTH, uintptr(i), uintptr(px(width)))
			}
		}
		c.fitColumns()
	}
}

func (p *page) show(group int) {
	p.active = group
	for _, c := range p.controls {
		if p.shown(c.item) {
			c.ShowWindow(co.SW_SHOWNA)
		} else {
			c.ShowWindow(co.SW_HIDE)
		}
	}
	p.main.InvalidateRect(nil, false)
}

// reshow re-evaluates visibleIf conditions on the active group. A page that
// is not on screen keeps its controls hidden.
func (p *page) reshow() {
	if p.pages[p.tab] == p {
		p.show(p.active)
	}
}

func (p *page) visible(group int) bool { return group == 0 || group == p.active }

// shown reports whether an item is visible: its group is active and its
// visibleIf condition, if any, holds.
func (p *page) shown(it item) bool {
	return p.visible(it.group) && (it.visibleIf == nil || it.visibleIf())
}

// when runs fn with a visibility condition for the items it creates. Nested
// conditions must all hold.
func (p *page) when(cond func() bool, fn func()) {
	old := p.visibleIf
	p.visibleIf = cond
	if old != nil {
		p.visibleIf = func() bool { return old() && cond() }
	}
	fn()
	p.visibleIf = old
}

// Decorations.
func (p *page) card(x, y, w, h int) {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, h}, false, true), kind: artCard})
}
func (p *page) line(x, y, w int) {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, 1}, false, false), kind: artLine})
}
func (p *page) text(x, y, w, h int, s string, f fontSpec, fg int) *decoration {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, h}, false, false), kind: artText, text: s, font: f, fg: fg})
	return &p.art[len(p.art)-1]
}

// heading is a page title.
func (p *page) heading(x, y, w int, s string) { p.text(x, y, w, 34, s, fontPage, ink) }

// title is a card section title.
func (p *page) title(x, y, w int, s string) { p.text(x, y, w, 22, s, fontCard, ink) }

// label sits left of or above a field and shares the field's height.
func (p *page) label(x, y, w int, s string) { p.text(x, y, w, fieldH, s, fontBody, labelInk) }

// caption is small muted helper text that may wrap.
func (p *page) caption(x, y, w, h int, s string) {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, h}, false, false), kind: artNote, text: s, font: fontCaption, fg: muted})
}

// dynamic text, such as a count or a selected date.
func (p *page) dynamic(x, y, w, h int, f fontSpec, fg int, flags co.DT, fn func() string) {
	d := p.text(x, y, w, h, "", f, fg)
	d.textFn, d.flags = fn, flags
}

// toned is dynamic text whose color carries meaning, such as a save state.
func (p *page) toned(x, y, w, h int, f fontSpec, flags co.DT, text func() string, fg func() int) {
	d := p.text(x, y, w, h, "", f, muted)
	d.textFn, d.fgFn, d.flags = text, fg, flags
}

// stepper paints a workflow such as ① 메모 → ② 검토 → ③ 저장.
func (p *page) stepper(x, y, w int, labels []string, active func() int) {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, 34}, false, false), kind: artSteps, labels: labels, step: active})
}

// pairs paints key-value rows 24 DIP apart and skips empty values.
func (p *page) pairs(x, y, w, h int, rows func() [][2]string) {
	p.art = append(p.art, decoration{item: p.newItem(rect{x, y, w, h}, false, false), kind: artPairs, pairs: rows})
}

// pillArt is a toned status pill, sized to its text inside x..x+w. A right
// pill keeps its right edge at x+w.
func (p *page) pillArt(x, y, w int, right bool, text func() string, t func() tone) {
	d := decoration{item: p.newItem(rect{x, y, w, 24}, false, false), kind: artPill, textFn: text, toneFn: t}
	if right {
		d.flags = co.DT_RIGHT
	}
	p.art = append(p.art, d)
}

// bar is the sticky action bar at the bottom of the content area.
func (p *page) bar() {
	p.art = append(p.art, decoration{item: p.newItem(rect{sidebarW, refH - footerH - actionBarH, refW - sidebarW, actionBarH}, false, false), kind: artBar})
}

// cardHead draws a card title with an optional short right-aligned hint
// (at most 40 characters) and an optional ⓘ tooltip at the right edge.
// x and w are the card's.
func (p *page) cardHead(x, y, w int, title, hint, tip string) {
	p.title(x+cardPad, y+14, 400, title)
	right := x + w - cardPad
	if tip != "" {
		p.right(func() { p.info(right-18, y+14, tip) })
		right -= 24
	}
	if hint != "" {
		p.dynamic(right-420, y+14, 420, 22, fontCaption, muted, co.DT_RIGHT, func() string { return hint })
	}
}

// with runs fn with a temporary anchor and box for the items it creates.
func (p *page) with(a anchor, box span, fn func()) {
	oldA, oldB := p.anchor, p.box
	p.anchor, p.box = a, box
	fn()
	p.anchor, p.box = oldA, oldB
}
func (p *page) right(fn func()) { p.with(anchorRight, p.box, fn) }
func (p *page) prop(fn func())  { p.with(anchorProp, p.box, fn) }

// inner lays out fields side by side between a and b, aligned with the
// lists and buttons of the same column at every width.
func (p *page) inner(a, b int, fn func()) { p.with(anchorInner, span{a, b}, fn) }
func (p *page) left(fn func())            { p.with(anchorLeft, p.box, fn) }
func (p *page) fill(fn func())            { p.with(anchorFill, p.box, fn) }

// Controls.
func (p *page) child(cls, text string, style co.WS, ex co.WS_EX, it item, kind ctlKind) *control {
	p.nextID++
	if kind != ctlStatic {
		style |= co.WS_TABSTOP
	}
	w, err := win.CreateWindowEx(ex, win.ClassNameStr(cls), text, co.WS_CHILD|style, win.POINT{}, win.SIZE{Cx: 1, Cy: 1}, p.main, win.HMENU(p.nextID), p.instance, 0)
	p.fail(err)
	c := &control{HWND: w, item: it, kind: kind}
	p.controls = append(p.controls, c)
	p.byHandle[w] = c
	return c
}

func (p *page) buttonKind(x, y, w int, title string, kind ctlKind, click func()) *control {
	c := p.child("BUTTON", title, co.WS(co.BS_OWNERDRAW), 0, p.newItem(rect{x, y, w, fieldH}, true, false), kind)
	c.click = click
	p.hover(c)
	return c
}
func (p *page) button(x, y, w int, title string, primary bool, click func()) *control {
	kind := ctlSecondary
	if primary {
		kind = ctlPrimary
	}
	return p.buttonKind(x, y, w, title, kind, click)
}
func (p *page) danger(x, y, w int, title string, click func()) *control {
	return p.buttonKind(x, y, w, title, ctlDanger, click)
}

// ghost is a borderless text button for low-emphasis actions such as 취소.
func (p *page) ghost(x, y, w int, title string, click func()) *control {
	return p.buttonKind(x, y, w, title, ctlGhost, click)
}
func (p *page) iconButton(x, y, w int, glyph string, click func()) *control {
	c := p.buttonKind(x, y, w, glyph, ctlSecondary, click)
	c.icon = true
	return c
}

// ghostIcon is a borderless Segoe icon button, such as a header refresh.
func (p *page) ghostIcon(x, y, w int, glyph string, click func()) *control {
	c := p.buttonKind(x, y, w, glyph, ctlGhost, click)
	c.icon = true
	return c
}

// infoButton is a blue pill that leads back to work in progress.
func (p *page) infoButton(x, y, w int, title string, click func()) *control {
	return p.buttonKind(x, y, w, title, ctlInfo, click)
}

// setKind changes the emphasis of a button, e.g. promoting 폴더 열기 to
// primary once a report is saved.
func (c *control) setKind(k ctlKind) {
	if c.kind != k {
		c.kind = k
		c.InvalidateRect(nil, false)
	}
}

// openSettings shows one settings sub-tab, such as groupLinks for Flow.
func (a *app) openSettings(group int) {
	a.navigate(settingsTab)
	if p := a.pages[settingsTab]; p != nil && a.tab == settingsTab && p.selectGroup != nil {
		p.selectGroup(group - 1)
	}
}
func (p *page) tabButton(x, y, w int, title string, click func()) *control {
	c := p.child("BUTTON", title, co.WS(co.BS_OWNERDRAW), 0, p.newItem(rect{x, y, w, 36}, true, false), ctlTab)
	c.click = click
	p.hover(c)
	return c
}

// tabBar draws an underline tab bar and returns a selector.
func (p *page) tabBar(x, y, w int, titles []string, widths []int, pick func(int)) []*control {
	var list []*control
	p.line(x, y+35, w)
	for i, t := range titles {
		list = append(list, p.tabButton(x, y, widths[i], t, func() { pick(i) }))
		x += widths[i] + 4
	}
	return list
}

func (p *page) check(x, y, w int, title string, value bool) *control {
	c := p.child("BUTTON", title, co.WS(co.BS_AUTOCHECKBOX), 0, p.newItem(rect{x, y, w, 28}, true, false), ctlCheck)
	c.setChecked(value)
	return c
}

// edit creates a framed text box. Taller boxes are multi-line.
func (p *page) edit(x, y, w, h int, text string, extra ...co.ES) *control {
	style := co.WS(co.ES_AUTOHSCROLL)
	multi := h > 40
	if multi {
		style = co.WS_VSCROLL | co.WS(co.ES_MULTILINE|co.ES_AUTOVSCROLL|co.ES_WANTRETURN)
	}
	readonly := false
	for _, s := range extra {
		style |= co.WS(s)
		readonly = readonly || s == co.ES_READONLY
	}
	c := p.child("EDIT", "", style, 0, p.newItem(rect{x, y, w, h}, w < 200 && p.anchor == anchorAuto, multi), ctlEdit)
	c.multiline, c.readonly, c.scroll = multi, readonly, multi
	send(c.HWND, co.EM_SETLIMITTEXT, 16<<20, 0)
	c.set(text)
	return c
}

// notepad is a borderless multi-line editor inside a card.
func (p *page) notepad(x, y, w, h int, text string) *control {
	c := p.edit(x, y, w, h, text)
	c.bare = true
	return c
}

// cue sets the placeholder of an empty edit. Windows shows cue banners in
// single-line edits only, so multi-line edits paint theirs in cueProc.
func (c *control) cue(s string) *control {
	switch {
	case c.kind != ctlEdit:
	case c.multiline:
		if c.cueText == s {
			return c
		}
		if s == "" {
			c.RemoveWindowSubclass(cueProc, 3)
		} else if c.cueText == "" {
			c.SetWindowSubclass(cueProc, 3, nil)
		}
		c.cueText = s
		c.InvalidateRect(nil, false)
	default:
		ptr, _ := windows.UTF16PtrFromString(s)
		send(c.HWND, co.WM(0x1501), 1, uintptr(unsafe.Pointer(ptr))) // EM_SETCUEBANNER
		runtime.KeepAlive(ptr)
	}
	return c
}

// editProc creates one callback per behavior, shared by all edit windows.
// Detach even when discard has already removed the control from byHandle.
func editProc(handle func(win.HWND, co.WM, win.WPARAM, win.LPARAM) uintptr) uintptr {
	var proc uintptr
	proc = syscall.NewCallback(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM, id, ref uintptr) uintptr {
		if msg == co.WM_NCDESTROY {
			w.RemoveWindowSubclass(proc, uint32(id))
			return w.DefSubclassProc(msg, wp, lp)
		}
		return handle(w, msg, wp, lp)
	})
	return proc
}

// Paint the background and cue together so an empty edit never flashes
// between the native background and the placeholder.
var cueProc = editProc(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	switch msg {
	case co.WM_SETFOCUS, co.WM_KILLFOCUS, co.WM_SETTEXT:
		result := w.DefSubclassProc(msg, wp, lp)
		w.InvalidateRect(nil, false)
		return result
	case co.WM_PAINT, co.WM_ERASEBKGND:
		a := hoverApp
		if a == nil || a.byHandle[w] == nil {
			break
		}
		c := a.byHandle[w]
		if c.cueText == "" || win.GetFocus() == w || send(w, co.WM_GETTEXTLENGTH, 0, 0) != 0 {
			break
		}
		if msg == co.WM_ERASEBKGND {
			return 1
		}
		var r win.RECT
		send(w, co.EM_GETRECT, 0, uintptr(unsafe.Pointer(&r)))
		a.paint(w, func(cv canvas, _, _ int) {
			cv.dpi = a.mainDPI()
			if (c.readonly && !c.bare) || !enabled(w) {
				client, _ := w.GetClientRect()
				cv.fillPx(client, readonlyFill)
			}
			cv.textPx(r, fontBody, faint, c.cueText, co.DT_WORDBREAK|co.DT_END_ELLIPSIS)
		})
		return 0
	}
	return w.DefSubclassProc(msg, wp, lp)
})

// dateEdit is a YYYY-MM-DD input. Digits are formatted as they are typed,
// and 20261012, 2026.10.12 or 2026년 10월 12일 become 2026-10-12 when the
// input loses focus, is pasted or is submitted.
func (p *page) dateEdit(x, y, w int, text string) *control {
	c := p.edit(x, y, w, fieldH, text).cue(cueDate)
	c.format, c.normalize, c.sep = inputfmt.FormatDateLive, inputfmt.NormalizeDate, '-'
	p.mask(c)
	return c
}

// timeEdit is an HH:MM input: 0930 becomes 09:30 as it is typed, and 930,
// 9 or 9시 30분 become 09:30 when the input loses focus, is pasted or is
// submitted.
func (p *page) timeEdit(x, y, w int, text string) *control {
	c := p.edit(x, y, w, fieldH, text).cue(cueTime)
	c.format, c.normalize, c.sep = inputfmt.FormatTimeLive, inputfmt.NormalizeTime, ':'
	p.mask(c)
	return c
}

func (p *page) mask(c *control) {
	hoverApp = p.app
	p.fail(c.SetWindowSubclass(maskProc, 2, nil))
}

// committed returns the value to submit: the normalized date or time, also
// shown in the input, or the trimmed text when it is blank or invalid, which
// validation then reports.
func (c *control) committed() string {
	v := c.value()
	if c.normalize != nil && v != "" {
		if out, ok := c.normalize(v); ok {
			if out != c.text() {
				c.set(out)
			}
			return out
		}
	}
	return v
}

// selection returns the selected UTF-16 range of an edit.
func (c *control) selection() (int, int) {
	var start, end uint32
	send(c.HWND, co.EM_GETSEL, uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&end)))
	return int(start), int(end)
}

// replace sets the text of an edit and places the caret, as an edit of the
// user: change handlers run, live formatting does not.
func (c *control) replace(text string, caret int) {
	c.set(text)
	send(c.HWND, co.EM_SETSEL, uintptr(caret), uintptr(caret))
}

// liveFormat formats a date or time edit after the user changed it.
func (c *control) liveFormat() {
	if c.format == nil || c.setting || c.formatting {
		return
	}
	start, _ := c.selection()
	text := c.text()
	out, caret, changed := c.format(text, start)
	if c.pasting {
		// Don't silently turn an invalid long number into a different,
		// valid date or time by truncating it in the live formatter.
		value, ok := c.normalize(text)
		if !ok {
			return
		}
		if value != out {
			out, caret, changed = value, len(utf16.Encode([]rune(value))), value != text
		}
	}
	if changed {
		c.formatting = true
		c.SetWindowText(out)
		send(c.HWND, co.EM_SETSEL, uintptr(caret), uintptr(caret))
		c.formatting = false
	}
}

// maskProc keeps date and time edits easy to correct: Backspace after a
// separator deletes the digit before it, Delete on a separator deletes the
// digit after it, and a pasted complete date or time is normalized at once.
var maskProc = editProc(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM) uintptr {
	var c *control
	if a := hoverApp; a != nil {
		c = a.byHandle[w]
	}
	if c == nil || c.format == nil {
		return w.DefSubclassProc(msg, wp, lp)
	}
	switch {
	case msg == co.WM_CHAR && wp == 0x08: // Backspace
		if start, end := c.selection(); start == end {
			if digits, at, ok := maskBackspace(c.text(), start, c.sep); ok {
				out, caret, _ := c.format(digits, at)
				c.replace(out, caret)
				return 0
			}
		}
	case msg == co.WM_KEYDOWN && wp == win.WPARAM(co.VK_DELETE):
		u := utf16.Encode([]rune(inputfmt.NormalizeDigits(c.text())))
		if start, end := c.selection(); start == end && start+1 < len(u) && rune(u[start]) == c.sep && u[start+1] >= '0' && u[start+1] <= '9' {
			send(w, co.EM_SETSEL, uintptr(start+1), uintptr(start+1))
		}
	case msg == co.WM_PASTE || (msg == co.WM_CHAR && wp == 0x16): // Paste or Ctrl+V
		// The native edit sends EN_CHANGE synchronously on a successful paste.
		wasPasting := c.pasting
		c.pasting = true
		result := w.DefSubclassProc(msg, wp, lp)
		c.pasting = wasPasting
		return result
	}
	return w.DefSubclassProc(msg, wp, lp)
})

// submitWith makes Enter in each input run the action of button b while it
// is enabled.
func submitWith(b *control, inputs ...*control) {
	for _, c := range inputs {
		c.submit = func() {
			if enabled(b.HWND) && b.click != nil {
				b.click()
			}
		}
	}
}

// reject reports an input error of a form: an amber toast, and for an error
// naming one of inputs, a red frame and the focus on that input.
func (p *page) reject(err error, inputs map[string]*control) {
	if c := inputs[errField(err)]; c != nil && c.HWND != 0 {
		if c.kind == ctlEdit {
			c.invalid = true
			p.invalidateFrame(c)
		}
		c.SetFocus()
	}
	p.caution(err)
}

// displayEdit is a read-only input that shows label(value) and returns the
// value, which a tooltip shows in full. Templates show a short name this way.
func (p *page) displayEdit(x, y, w int, value string, label func(string) string) *control {
	hoverApp = p.app
	c := p.edit(x, y, w, fieldH, "", co.ES_READONLY)
	c.display = label
	// Not a tab stop: the buttons beside it change the value.
	if style, err := c.Style(); err == nil {
		_, _ = c.SetWindowLongPtr(co.GWLP_STYLE, uintptr(style&^co.WS_TABSTOP))
	}
	if tt := p.tooltipWindow(); tt != 0 {
		text, _ := windows.UTF16PtrFromString(value)
		ti := toolInfo{flags: ttfIdIsHwnd | ttfSubclass, hwnd: p.main, id: uintptr(c.HWND), instance: p.instance, text: text}
		ti.size = uint32(unsafe.Sizeof(ti))
		c.tip = send(tt, ttmAddTool, 0, uintptr(unsafe.Pointer(&ti))) != 0
		c.tipReal = c.tip
		runtime.KeepAlive(text)
	}
	c.set(value)
	return c
}

// updateTip shows the current real value in the tooltip of a display edit.
func (c *control) updateTip() {
	a := hoverApp
	if !c.tipReal || a == nil || a.tooltip == 0 {
		return
	}
	text, _ := windows.UTF16PtrFromString(c.real)
	ti := toolInfo{hwnd: a.main, id: uintptr(c.HWND), instance: a.instance, text: text}
	ti.size = uint32(unsafe.Sizeof(ti))
	send(a.tooltip, ttmUpdateTipText, 0, uintptr(unsafe.Pointer(&ti)))
	runtime.KeepAlive(text)
}

func (p *page) combo(x, y, w int, values []string, index int) *control {
	c := p.child("COMBOBOX", "", co.WS(co.CBS_DROPDOWNLIST|co.CBS_OWNERDRAWFIXED|co.CBS_HASSTRINGS)|co.WS_VSCROLL, 0, p.newItem(rect{x, y, w, fieldH}, w < 200 && p.anchor == anchorAuto, false), ctlCombo)
	c.options(values, index)
	return c
}
func (c *control) options(values []string, index int) {
	send(c.HWND, co.CB_RESETCONTENT, 0, 0)
	for _, v := range values {
		ptr, _ := windows.UTF16PtrFromString(v)
		send(c.HWND, co.CB_ADDSTRING, 0, uintptr(unsafe.Pointer(ptr)))
		runtime.KeepAlive(ptr)
	}
	c.choose(index)
}
func (c *control) choose(index int) { send(c.HWND, co.CB_SETCURSEL, uintptr(index), 0) }
func (c *control) index() int       { return int(int32(send(c.HWND, co.CB_GETCURSEL, 0, 0))) }
func (c *control) checked() bool    { return send(c.HWND, co.BM_GETCHECK, 0, 0) == 1 }
func (c *control) setChecked(v bool) {
	var check uintptr
	if v {
		check = 1
	}
	send(c.HWND, co.BM_SETCHECK, check, 0)
}
func (c *control) text() string {
	if c.display != nil {
		return c.real
	}
	v, _ := c.GetWindowText()
	return strings.ReplaceAll(v, "\r\n", "\n")
}
func (c *control) value() string { return strings.TrimSpace(c.text()) }

// set changes the text as the program, not the user: change handlers run,
// live date and time formatting does not.
func (c *control) set(v string) {
	if c.display != nil {
		c.real = v
		v = c.display(v)
		c.updateTip()
	}
	c.setting = true
	c.SetWindowText(strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\n", "\r\n"))
	c.setting = false
	if c.kind < ctlEdit {
		c.InvalidateRect(nil, false)
	}
	if c.multiline && hoverApp != nil {
		c.syncScroll(hoverApp.lineH, hoverApp.mainDPI())
	}
}

//go:uintptrescapes
func send(h win.HWND, msg co.WM, wp, lp uintptr) uintptr {
	v, _ := h.SendMessage(msg, win.WPARAM(wp), win.LPARAM(lp))
	return v
}

func (a *app) dispatch(msg *win.MSG) {
	if msg.Msg == co.WM_KEYDOWN && a.shortcut(msg) {
		return
	}
	if msg.Msg == co.WM_KEYDOWN && msg.WParam == 9 && a.main.IsDialogMessage(msg) {
		return
	}
	win.TranslateMessage(msg)
	win.DispatchMessage(msg)
}

// shortcut handles keyboard shortcuts of the main window and reports whether
// the key was consumed: Enter in a single-line edit and Ctrl+Enter in any
// input submit it when it has a submit action, Ctrl+A selects all text in an
// edit, Ctrl+S saves the settings page and Esc dismisses the active toast.
func (a *app) shortcut(msg *win.MSG) bool {
	inMain := msg.HWnd == a.main || a.byHandle[msg.HWnd] != nil
	ctrl, _ := win.GetKeyState(co.VK_CONTROL)
	switch {
	case msg.WParam == win.WPARAM(co.VK_RETURN) && ctrl:
		if c := a.byHandle[msg.HWnd]; c != nil && c.submit != nil {
			c.committed()
			c.submit()
			return true
		}
	case msg.WParam == win.WPARAM(co.VK_RETURN):
		// A single-line edit swallows Enter even without an action, which
		// would otherwise beep.
		if c := a.byHandle[msg.HWnd]; c != nil && c.kind == ctlEdit && !c.multiline {
			if c.submit != nil {
				c.committed()
				c.submit()
			}
			return true
		}
	case msg.WParam == 'A' && ctrl:
		if cls, _ := msg.HWnd.GetClassName(); strings.EqualFold(cls, "Edit") {
			send(msg.HWnd, co.EM_SETSEL, 0, ^uintptr(0))
			return true
		}
	case msg.WParam == 'S' && ctrl && inMain && a.tab == settingsTab:
		if p := a.pages[settingsTab]; p != nil && p.saveForm != nil {
			p.saveForm()
			return true
		}
	case msg.WParam == win.WPARAM(co.VK_ESCAPE) && a.toastVisible():
		a.hideToast()
		return true
	}
	return false
}

func (p *page) statusText(x, y, w int) *control {
	return p.child("STATIC", "", co.WS(co.SS_CENTERIMAGE|co.SS_NOPREFIX|co.SS_ENDELLIPSIS), 0, p.newItem(rect{x, y, w, fieldH}, true, false), ctlStatic)
}

// chip is a status static drawn as a toned pill that fits its text, at most
// w DIP wide. Set its text with setChip.
func (p *page) chip(x, y, w int) *control {
	c := p.child("STATIC", "", co.WS(co.SS_CENTERIMAGE|co.SS_NOPREFIX|co.SS_ENDELLIPSIS), 0, p.newItem(rect{x, y, w, 28}, true, false), ctlStatic)
	c.chip = true
	return c
}

// setTone sets the text and tone of a static.
func (c *control) setTone(text string, t tone) {
	c.tone = t
	if c.chip {
		c.bg = t.style().fill
	}
	c.set(text)
	c.InvalidateRect(nil, true)
}

// setChip updates a chip and resizes its pill to the new text.
func (p *page) setChip(c *control, text string, t tone) {
	c.setTone(text, t)
	_, _, dpi := p.clientDIP()
	p.place(c, dpi)
	p.main.InvalidateRect(nil, false)
}

// Tooltip constants of comctl32.
const (
	ttsAlwaysTip      = 0x01
	ttsNoPrefix       = 0x02
	ttfIdIsHwnd       = 0x01
	ttfSubclass       = 0x10
	ttmSetDelayTime   = co.WM_USER + 3
	ttmSetMaxTipWidth = co.WM_USER + 24
	ttmAddTool        = co.WM_USER + 50 // TTM_ADDTOOLW
	ttmDelTool        = co.WM_USER + 51 // TTM_DELTOOLW
	ttmUpdateTipText  = co.WM_USER + 57 // TTM_UPDATETIPTEXTW
	ssNotify          = 0x0100
)

// TOOLINFOW without lpReserved, accepted by every comctl32 version.
type toolInfo struct {
	size, flags uint32
	hwnd        win.HWND
	id          uintptr
	rect        win.RECT
	instance    win.HINSTANCE
	text        *uint16
	lParam      uintptr
}

// tooltipWindow creates the shared tooltip window on first use. It returns 0
// when tooltips are unavailable, which only loses the hover text.
func (a *app) tooltipWindow() win.HWND {
	if a.tooltip != 0 || a.tooltipFailed {
		return a.tooltip
	}
	_ = win.InitCommonControlsEx(co.ICC_BAR_CLASSES)
	w, err := win.CreateWindowEx(co.WS_EX_TOPMOST, win.ClassNameStr("tooltips_class32"), "", co.WS_POPUP|co.WS(ttsAlwaysTip|ttsNoPrefix),
		win.POINT{}, win.SIZE{}, a.main, 0, a.instance, 0)
	if err != nil {
		a.tooltipFailed = true
		return 0
	}
	a.tooltip = w
	send(w, ttmSetMaxTipWidth, 0, uintptr(a.px(360)))
	send(w, ttmSetDelayTime, 2, 20000) // TTDT_AUTOPOP
	send(w, ttmSetDelayTime, 3, 250)   // TTDT_INITIAL
	return w
}

// info places a compact ⓘ icon that shows tip on hover, moving explanations
// out of the page into a tooltip.
func (p *page) info(x, y int, tip string) *control {
	glyph := "ⓘ"
	if p.fontFor(fontGlyph, p.mainDPI()) != 0 {
		glyph = "\ue946"
	}
	c := p.child("STATIC", glyph, co.WS(co.SS_CENTER|co.SS_CENTERIMAGE|co.SS_NOPREFIX|ssNotify), 0, p.newItem(rect{x, y, 18, 22}, true, false), ctlStatic)
	c.icon = true
	if tt := p.tooltipWindow(); tt != 0 {
		text, _ := windows.UTF16PtrFromString(tip)
		ti := toolInfo{flags: ttfIdIsHwnd | ttfSubclass, hwnd: p.main, id: uintptr(c.HWND), instance: p.instance, text: text}
		ti.size = uint32(unsafe.Sizeof(ti))
		c.tip = send(tt, ttmAddTool, 0, uintptr(unsafe.Pointer(&ti))) != 0
		runtime.KeepAlive(text)
	}
	return c
}

// untip removes a control from the tooltip window before it is destroyed.
func (a *app) untip(c *control) {
	if !c.tip || a.tooltip == 0 {
		return
	}
	ti := toolInfo{hwnd: a.main, id: uintptr(c.HWND)}
	ti.size = uint32(unsafe.Sizeof(ti))
	send(a.tooltip, ttmDelTool, 0, uintptr(unsafe.Pointer(&ti)))
	c.tip = false
}
