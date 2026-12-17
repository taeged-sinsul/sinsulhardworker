package ui

import (
	"runtime"
	"strings"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"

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
	navTop, navH = 84, 44
	fieldH       = 34
)

type rect struct{ x, y, w, h int }
type span struct{ a, b int }

type anchor uint8

const (
	anchorAuto  anchor = iota
	anchorFill         // keep both distances to the box edges
	anchorLeft         // fixed width, keep the distance to the left edge
	anchorRight        // fixed width, keep the distance to the right edge
	anchorProp         // scale with the columns
)

// item is anything placed on a page.
type item struct {
	rect
	group    int
	anchor   anchor
	box      span // reference box for anchoring; zero means the column
	stretchy bool // may grow taller
	fixedW   bool
}

type artKind uint8

const (
	artText artKind = iota
	artCard
	artLine
	artNote // wrapped caption
)

type decoration struct {
	item
	kind   artKind
	text   string
	textFn func() string
	font   fontSpec
	fg     int
	flags  co.DT
}

type ctlKind uint8

const (
	ctlSecondary ctlKind = iota
	ctlPrimary
	ctlDanger
	ctlTab
	ctlEdit
	ctlList
	ctlCombo
	ctlCheck
	ctlStatic
)

type control struct {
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
	it := item{rect: r, group: p.group, anchor: p.anchor, box: p.box, fixedW: fixedW, stretchy: stretchy}
	if it.anchor == anchorAuto {
		it.anchor = anchorFill
		if fixedW {
			it.anchor = anchorLeft
		}
	}
	return it
}

// clientDIP is the main client area in DIP.
func (a *app) clientDIP() (int, int, int) {
	area, _ := a.main.GetClientRect()
	dpi := a.main.GetDpiForWindow()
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
	switch it.anchor {
	case anchorProp:
		x0 := m(r.x)
		if !it.fixedW {
			r.w = m(r.x+r.w) - x0
		}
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
	if height >= refH {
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

func (a *app) px(n int) int32 { return platform.Scale(int32(n), a.main.GetDpiForWindow()) }

func (p *page) layout() {
	_, _, dpi := p.clientDIP()
	px := func(n int) int32 { return platform.Scale(int32(n), dpi) }
	for _, c := range p.controls {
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
		}
		c.MoveWindow(win.POINT{X: x, Y: y}, win.SIZE{Cx: max(w, 1), Cy: max(h, 1)}, true)
		send(c.HWND, co.WM_SETFONT, uintptr(p.font), 1)
		switch c.kind {
		case ctlEdit:
			if c.multiline {
				c.formatRect(dpi)
				c.syncScroll(p.lineH)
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
}

func (p *page) show(group int) {
	p.active = group
	for _, c := range p.controls {
		if c.group == 0 || c.group == group {
			c.ShowWindow(co.SW_SHOWNA)
		} else {
			c.ShowWindow(co.SW_HIDE)
		}
	}
	p.main.InvalidateRect(nil, false)
}

func (p *page) visible(group int) bool { return group == 0 || group == p.active }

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

// with runs fn with a temporary anchor and box for the items it creates.
func (p *page) with(a anchor, box span, fn func()) {
	oldA, oldB := p.anchor, p.box
	p.anchor, p.box = a, box
	fn()
	p.anchor, p.box = oldA, oldB
}
func (p *page) right(fn func()) { p.with(anchorRight, p.box, fn) }
func (p *page) prop(fn func())  { p.with(anchorProp, p.box, fn) }
func (p *page) left(fn func())  { p.with(anchorLeft, p.box, fn) }
func (p *page) fill(fn func())  { p.with(anchorFill, p.box, fn) }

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
func (p *page) iconButton(x, y, w int, glyph string, click func()) *control {
	c := p.buttonKind(x, y, w, glyph, ctlSecondary, click)
	c.icon = true
	return c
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

func (c *control) cue(s string) *control {
	ptr, _ := windows.UTF16PtrFromString(s)
	send(c.HWND, co.WM(0x1501), 1, uintptr(unsafe.Pointer(ptr))) // EM_SETCUEBANNER
	runtime.KeepAlive(ptr)
	return c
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
	v, _ := c.GetWindowText()
	return strings.ReplaceAll(v, "\r\n", "\n")
}
func (c *control) value() string { return strings.TrimSpace(c.text()) }
func (c *control) set(v string) {
	c.SetWindowText(strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\n", "\r\n"))
	if c.kind < ctlEdit {
		c.InvalidateRect(nil, false)
	}
	if c.multiline && hoverApp != nil {
		c.syncScroll(hoverApp.lineH)
	}
}

//go:uintptrescapes
func send(h win.HWND, msg co.WM, wp, lp uintptr) uintptr {
	v, _ := h.SendMessage(msg, win.WPARAM(wp), win.LPARAM(lp))
	return v
}

func (a *app) dispatch(msg *win.MSG) {
	if msg.Msg == co.WM_KEYDOWN && msg.WParam == 'A' {
		if down, _ := win.GetKeyState(co.VK_CONTROL); down {
			if cls, _ := msg.HWnd.GetClassName(); strings.EqualFold(cls, "Edit") {
				send(msg.HWnd, co.EM_SETSEL, 0, ^uintptr(0))
				return
			}
		}
	}
	if msg.Msg == co.WM_KEYDOWN && msg.WParam == 9 && a.main.IsDialogMessage(msg) {
		return
	}
	win.TranslateMessage(msg)
	win.DispatchMessage(msg)
}

func (p *page) statusText(x, y, w int) *control {
	return p.child("STATIC", "", co.WS(co.SS_CENTERIMAGE|co.SS_NOPREFIX), 0, p.newItem(rect{x, y, w, fieldH}, true, false), ctlStatic)
}
