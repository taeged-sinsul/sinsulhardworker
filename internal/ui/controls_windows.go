package ui

import (
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf8"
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

var (
	imageListCreate = windows.NewLazySystemDLL("comctl32.dll").NewProc("ImageList_Create")
	imageListFree   = windows.NewLazySystemDLL("comctl32.dll").NewProc("ImageList_Destroy")
)

func (p *page) list(x, y, w, h int, headers []string, widths ...int) *control {
	c := p.child("SysListView32", "", co.WS(co.LVS_REPORT|co.LVS_SINGLESEL|co.LVS_SHOWSELALWAYS), 0, p.newItem(rect{x, y, w, h}, false, true), ctlList)
	// The Explorer theme draws full-height column separators on current
	// Windows 11 builds, so rows are styled through NM_CUSTOMDRAW instead.
	send(c.HWND, co.LVM_SETEXTENDEDLISTVIEWSTYLE, 0, uintptr(co.LVS_EX_FULLROWSELECT|co.LVS_EX_DOUBLEBUFFER))
	send(c.HWND, co.WM(0x127), 0x10001, 0) // WM_CHANGEUISTATE: UIS_SET, UISF_HIDEFOCUS
	c.columns = widths
	for i, v := range headers {
		col := win.LVCOLUMN{Mask: co.LVCF_TEXT | co.LVCF_WIDTH, Cx: 100}
		buf, _ := windows.UTF16FromString(v)
		col.SetPszText(buf)
		send(c.HWND, co.LVM_INSERTCOLUMN, uintptr(i), uintptr(unsafe.Pointer(&col)))
		runtime.KeepAlive(&col)
	}
	return c
}

// rowHeight gives list rows room to breathe through a one pixel wide image list.
func (c *control) rowHeight(dpi int) {
	if c.imageDpi == dpi {
		return
	}
	h, _, _ := imageListCreate.Call(1, uintptr(platform.Scale(30, dpi)), 0x20, 1, 0) // ILC_COLOR32
	if h == 0 {
		return
	}
	send(c.HWND, co.WM(0x1003), 1, h) // LVM_SETIMAGELIST, LVSIL_SMALL
	if c.imageList != 0 {
		imageListFree.Call(c.imageList)
	}
	c.imageList, c.imageDpi = h, dpi
}

func (c *control) selectedRow() int {
	return int(int32(send(c.HWND, co.LVM_GETNEXTITEM, ^uintptr(0), uintptr(co.LVNI_SELECTED))))
}
func (c *control) selectRow(index int) {
	state := win.LVITEM{StateMask: co.LVIS_SELECTED | co.LVIS_FOCUSED}
	if index >= 0 {
		state.State = state.StateMask
	}
	send(c.HWND, co.LVM_SETITEMSTATE, uintptr(index), uintptr(unsafe.Pointer(&state)))
	if index >= 0 {
		send(c.HWND, co.LVM_ENSUREVISIBLE, uintptr(index), 0)
	}
}
func (c *control) rows(rows [][]string, selection int) {
	fn := c.change
	c.change = nil
	visible := c.IsWindowVisible()
	if visible {
		send(c.HWND, co.WM_SETREDRAW, 0, 0)
	}
	send(c.HWND, co.LVM_DELETEALLITEMS, 0, 0)
	for i, row := range rows {
		for j, s := range row {
			item := win.LVITEM{Mask: co.LVIF_TEXT, IItem: int32(i), ISubItem: int32(j)}
			buf, _ := windows.UTF16FromString(strings.ReplaceAll(s, "\n", " "))
			item.SetPszText(buf)
			msg := co.WM(co.LVM_SETITEMTEXT)
			if j == 0 {
				msg = co.LVM_INSERTITEM
			}
			send(c.HWND, msg, uintptr(i), uintptr(unsafe.Pointer(&item)))
			runtime.KeepAlive(&item)
		}
	}
	if selection >= 0 && selection < len(rows) {
		c.selectRow(selection)
	}
	c.fitColumns()
	if visible {
		send(c.HWND, co.WM_SETREDRAW, 1, 0)
	}
	c.InvalidateRect(nil, true)
	c.change = fn
}

// fitColumns stretches the flexible last column to the list's client width.
func (c *control) fitColumns() {
	for i, width := range c.columns {
		if width == 0 {
			send(c.HWND, co.LVM_SETCOLUMNWIDTH, uintptr(i), ^uintptr(1)) // LVSCW_AUTOSIZE_USEHEADER
		}
	}
}

// NMLVCUSTOMDRAW up to iSubItem.
type listDraw struct {
	hdr       win.NMHDR
	stage     uint32
	hdc       win.HDC
	rc        win.RECT
	item      uintptr
	state     uint32
	param     uintptr
	text, bkg win.COLORREF
	subItem   int32
}

const nmCustomDraw = -12

// customDraw paints list rows with the app palette.
func (c *control) customDraw(d *listDraw) uintptr {
	switch d.stage {
	case 1: // CDDS_PREPAINT
		return 0x20 // CDRF_NOTIFYITEMDRAW
	case 0x10001: // CDDS_ITEMPREPAINT
		d.text, d.bkg = color(body), color(white)
		if send(c.HWND, co.LVM_GETITEMSTATE, d.item, uintptr(co.LVIS_SELECTED)) != 0 {
			d.state &^= 0x1 | 0x10 // CDIS_SELECTED, CDIS_FOCUS
			d.text, d.bkg = color(ink), color(pale)
		}
		return 0x2 // CDRF_NEWFONT
	}
	return 0
}

// formatRect pads multi-line text inside its frame.
func (c *control) formatRect(dpi int) {
	pad, top := platform.Scale(8, dpi)-2, platform.Scale(6, dpi)-2
	if c.bare {
		pad, top = platform.Scale(4, dpi), platform.Scale(4, dpi)
	}
	in, _ := c.GetClientRect()
	r := win.RECT{Left: pad, Top: top, Right: in.Right - pad, Bottom: in.Bottom - top}
	send(c.HWND, co.EM_SETRECT, 0, uintptr(unsafe.Pointer(&r)))
}

var showScrollBar = windows.NewLazySystemDLL("user32.dll").NewProc("ShowScrollBar")

// syncScroll shows the vertical scroll bar only while text overflows.
func (c *control) syncScroll(lineH int32) {
	if !c.multiline || lineH <= 0 {
		return
	}
	var r win.RECT
	send(c.HWND, co.EM_GETRECT, 0, uintptr(unsafe.Pointer(&r)))
	lines := int32(send(c.HWND, co.EM_GETLINECOUNT, 0, 0))
	need := lines*lineH > r.Bottom-r.Top
	if need == c.scroll {
		return
	}
	c.scroll = need
	var show uintptr
	if need {
		show = 1
	}
	showScrollBar.Call(uintptr(c.HWND), 1, show) // SB_VERT
	c.formatRect(c.GetDpiForWindow())
}

// atBottom reports whether a multi-line edit shows its last line.
func (c *control) atBottom(lineH int32) bool {
	if lineH <= 0 {
		return true
	}
	var r win.RECT
	send(c.HWND, co.EM_GETRECT, 0, uintptr(unsafe.Pointer(&r)))
	first := int32(send(c.HWND, co.EM_GETFIRSTVISIBLELINE, 0, 0))
	lines := int32(send(c.HWND, co.EM_GETLINECOUNT, 0, 0))
	return first+max((r.Bottom-r.Top)/lineH, 1) >= lines
}

// NMLVEMPTYMARKUP for LVN_GETEMPTYMARKUP.
type emptyMarkup struct {
	hdr    win.NMHDR
	flags  uint32
	markup [2084]uint16
}

const lvnGetEmptyMarkup = -187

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

// Hover tracking for owner-drawn buttons uses one shared subclass procedure.
var (
	hoverApp  *app
	hoverProc = syscall.NewCallback(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM, id, ref uintptr) uintptr {
		if a := hoverApp; a != nil {
			if c := a.byHandle[w]; c != nil {
				switch msg {
				case co.WM_MOUSEMOVE:
					if !c.hot {
						c.hot = true
						t := win.TRACKMOUSEEVENT{DwFlags: co.TME_LEAVE, HwndTrack: w}
						t.SetCbSize()
						win.TrackMouseEvent(&t)
						w.InvalidateRect(nil, false)
					}
				case co.WM_MOUSELEAVE:
					c.hot = false
					w.InvalidateRect(nil, false)
				case co.WM_SETCURSOR:
					if enabled(w) {
						setCursor.Call(uintptr(handCursor()))
						return 1
					}
				}
			}
		}
		return w.DefSubclassProc(msg, wp, lp)
	})
	setCursor = windows.NewLazySystemDLL("user32.dll").NewProc("SetCursor")
	isEnabled = windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowEnabled")
	hand      win.HCURSOR
)

func enabled(w win.HWND) bool {
	ok, _, _ := isEnabled.Call(uintptr(w))
	return ok != 0
}

func handCursor() win.HCURSOR {
	if hand == 0 {
		hand, _ = win.HINSTANCE(0).LoadCursor(win.CursorResIdc(co.IDC_HAND))
	}
	return hand
}

func (p *page) hover(c *control) {
	hoverApp = p.app
	c.SetWindowSubclass(hoverProc, 1, nil)
}

// drawButton paints every owner-drawn button and tab.
func (a *app) drawButton(d *win.DRAWITEMSTRUCT) {
	c := a.byHandle[d.HwndItem]
	if c == nil {
		return
	}
	cv := canvas{dc: d.Hdc, dpi: a.main.GetDpiForWindow(), app: a}
	r := d.RcItem
	pressed := d.ItemState&co.ODS_SELECTED != 0
	disabled := d.ItemState&co.ODS_DISABLED != 0
	cv.fillPx(r, white)
	text := c.text()
	font := fontBody
	if c.icon {
		font = fontGlyph
	}
	switch c.kind {
	case ctlTab:
		fg := muted
		if c.hot && !c.selected {
			fg = ink
			cv.roundPx(win.RECT{Left: r.Left, Top: r.Top + cv.px(3), Right: r.Right, Bottom: r.Bottom - cv.px(5)}, cv.px(5), hoverFill, hoverFill)
		}
		if c.selected {
			fg, font = blue, fontBodyBold
			cv.fillPx(win.RECT{Left: r.Left, Top: r.Bottom - cv.pxf(25), Right: r.Right, Bottom: r.Bottom}, blue)
		}
		inner := r
		inner.Bottom -= cv.px(2)
		cv.textPx(inner, font, fg, text, co.DT_CENTER)
		return
	case ctlPrimary:
		bg := blue
		if pressed || c.hot {
			bg = blueDark
		}
		if disabled {
			bg = blueDisabled
		}
		cv.roundPx(r, cv.px(5), bg, bg)
		cv.textPx(r, font, white, text, co.DT_CENTER)
	case ctlDanger:
		bg, border, fg := white, red, red
		if c.hot || pressed {
			bg = redFill
		}
		if disabled {
			border, fg = line, faint
		}
		cv.roundPx(r, cv.px(5), border, bg)
		cv.textPx(r, font, fg, text, co.DT_CENTER)
	default:
		bg, border, fg := white, inputLine, body
		if c.hot {
			bg = hoverFill
		}
		if pressed {
			bg = pressFill
		}
		if disabled {
			bg, border, fg = white, line, faint
		}
		cv.roundPx(r, cv.px(5), border, bg)
		cv.textPx(r, font, fg, text, co.DT_CENTER)
	}
	if d.ItemState&co.ODS_FOCUS != 0 && d.ItemState&co.ODS(0x200) == 0 { // ODS_NOFOCUSRECT
		in := cv.px(3)
		cv.framePx(win.RECT{Left: r.Left + in, Top: r.Top + in, Right: r.Right - in, Bottom: r.Bottom - in}, focusRing)
	}
}

// MEASUREITEMSTRUCT.
type measureItem struct {
	ctlType, ctlID, item, width, height uint32
	data                                uintptr
}

// drawCombo paints owner-drawn combo box text vertically centred.
func (a *app) drawCombo(d *win.DRAWITEMSTRUCT) {
	cv := canvas{dc: d.Hdc, dpi: a.main.GetDpiForWindow(), app: a}
	r := d.RcItem
	edit := d.ItemState&co.ODS(0x1000) != 0 // ODS_COMBOBOXEDIT
	disabled := d.ItemState&co.ODS_DISABLED != 0
	bg, fg := white, body
	switch {
	case disabled:
		bg, fg = readonlyFill, faint
	case !edit && d.ItemState&co.ODS_SELECTED != 0:
		bg, fg = pale, ink
	}
	cv.fillPx(r, bg)
	if d.ItemID == ^uint32(0) {
		return
	}
	n := int(send(d.HwndItem, co.CB_GETLBTEXTLEN, uintptr(d.ItemID), 0))
	if n <= 0 {
		return
	}
	buf := make([]uint16, n+1)
	send(d.HwndItem, co.CB_GETLBTEXT, uintptr(d.ItemID), uintptr(unsafe.Pointer(&buf[0])))
	pad := cv.px(10)
	if edit {
		pad = cv.px(6)
	}
	r.Left += pad
	r.Right -= cv.px(4)
	cv.textPx(r, fontBody, fg, windows.UTF16ToString(buf), 0)
}

// A stored credential never enters the edit buffer, even as placeholder text.
type secretField struct {
	input, status    *control
	key              string
	length           int
	clearing, linked bool
}

func (p *page) statusText(x, y, w int) *control {
	return p.child("STATIC", "", co.WS(co.SS_CENTERIMAGE|co.SS_NOPREFIX), 0, p.newItem(rect{x, y, w, fieldH}, true, false), ctlStatic)
}

func (p *page) secretField(y int, key string) *secretField {
	f := &secretField{key: key, input: p.edit(fieldX, y, 398, fieldH, "", co.ES_PASSWORD)}
	f.input.secret = f
	send(f.input.HWND, co.EM_SETPASSWORDCHAR, '●', 0)
	p.fail(f.input.SetWindowSubclass(secretProc, 1, nil))
	p.right(func() {
		f.status = p.statusText(812, y, 220)
		p.button(1040, y, 76, "지우기", false, func() {
			f.input.set("")
			f.clearing = true
			f.render()
		})
	})
	f.input.change = func() {
		if send(f.input.HWND, co.WM_GETTEXTLENGTH, 0, 0) > 0 {
			f.clearing = false
		}
		f.render()
	}
	f.reload(platform.Credentials{Store: p.store})
	return f
}

func (f *secretField) reload(creds platform.Credentials) {
	b, _ := creds.Load(f.key)
	f.length = utf8.RuneCount(b)
	clear(b)
	f.render()
}

func (f *secretField) render() {
	text := "○ 미등록"
	switch {
	case f.clearing:
		text = "● 삭제 예정"
	case send(f.input.HWND, co.WM_GETTEXTLENGTH, 0, 0) > 0:
		text = "● 변경 예정"
	case f.length > 0:
		suffix := ""
		if f.linked {
			suffix = " · 서버 연동"
		}
		text = fmt.Sprintf("● 저장됨 (%d자%s)", f.length, suffix)
	}
	f.status.set(text)
	f.input.InvalidateRect(nil, true)
}

func (f *secretField) save(creds platform.Credentials) (*string, error) {
	if f.clearing {
		return new(string), creds.Delete(f.key)
	}
	value := f.input.value()
	if value == "" {
		return nil, nil
	}
	b := []byte(value)
	defer clear(b)
	return &value, creds.Save(f.key, b)
}

var secretProc = syscall.NewCallback(func(w win.HWND, msg co.WM, wp win.WPARAM, lp win.LPARAM, id, ref uintptr) uintptr {
	result := w.DefSubclassProc(msg, wp, lp)
	switch msg {
	case co.WM_SETFOCUS, co.WM_KILLFOCUS:
		w.InvalidateRect(nil, true)
	case co.WM_PAINT:
		a := hoverApp
		if a == nil || a.byHandle[w] == nil || win.GetFocus() == w {
			return result
		}
		f := a.byHandle[w].secret
		if f == nil || f.clearing || f.length == 0 || send(w, co.WM_GETTEXTLENGTH, 0, 0) != 0 {
			return result
		}
		dc, err := w.GetDC()
		if err != nil {
			return result
		}
		defer w.ReleaseDC(dc)
		old, err := dc.SelectObjectFont(a.font)
		if err != nil {
			return result
		}
		defer dc.SelectObjectFont(old)
		size, _ := dc.GetTextExtentPoint32("●")
		r, _ := w.GetClientRect()
		r.Left = a.px(8)
		r.Right -= r.Left
		if size.Cx > 0 && r.Right > r.Left {
			n := min(f.length, int((r.Right-r.Left)/size.Cx))
			cv := canvas{dc: dc, dpi: w.GetDpiForWindow(), app: a}
			cv.textPx(r, fontBody, ink, strings.Repeat("●", n), 0)
		}
	}
	return result
})
