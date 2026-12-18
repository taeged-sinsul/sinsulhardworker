package ui

import (
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"

	platform "sinsulhardworker/internal/platform/windows"
)

var (
	imageListCreate = windows.NewLazySystemDLL("comctl32.dll").NewProc("ImageList_Create")
	imageListFree   = windows.NewLazySystemDLL("comctl32.dll").NewProc("ImageList_Destroy")
)

// list is a report list with a column header. A width of 0 makes a column
// flexible; the last flexible column fills the list.
func (p *page) list(x, y, w, h int, headers []string, widths ...int) *control {
	return p.listView(0, x, y, w, h, headers, widths)
}

// plainList is a list without a column header, for lists whose rows explain
// themselves, such as chat rooms or projects.
func (p *page) plainList(x, y, w, h int, headers []string, widths ...int) *control {
	return p.listView(co.LVS_NOCOLUMNHEADER, x, y, w, h, headers, widths)
}

func (p *page) listView(extra co.LVS, x, y, w, h int, headers []string, widths []int) *control {
	c := p.child("SysListView32", "", co.WS(co.LVS_REPORT|co.LVS_SINGLESEL|co.LVS_SHOWSELALWAYS|extra), 0, p.newItem(rect{x, y, w, h}, false, true), ctlList)
	// The Explorer theme draws full-height column separators on current
	// Windows 11 builds, so rows are styled through NM_CUSTOMDRAW instead.
	send(c.HWND, co.LVM_SETEXTENDEDLISTVIEWSTYLE, 0, uintptr(co.LVS_EX_FULLROWSELECT|co.LVS_EX_DOUBLEBUFFER))
	send(c.HWND, co.WM(0x127), 0x10001, 0) // WM_CHANGEUISTATE: UIS_SET, UISF_HIDEFOCUS
	c.columns = widths
	for i, v := range headers {
		c.insertColumn(i, v)
	}
	c.ncols = len(headers)
	return c
}

func (c *control) insertColumn(i int, header string) {
	col := win.LVCOLUMN{Mask: co.LVCF_TEXT | co.LVCF_WIDTH, Cx: 100}
	buf, _ := windows.UTF16FromString(header)
	col.SetPszText(buf)
	send(c.HWND, co.LVM_INSERTCOLUMN, uintptr(i), uintptr(unsafe.Pointer(&col)))
	runtime.KeepAlive(&col)
}

// setColumns replaces every column after the first, which a ListView cannot
// delete, e.g. to drop a calendar column while only one calendar exists.
// Place the list again afterwards to apply the widths.
func (c *control) setColumns(headers []string, widths []int) {
	for i := c.ncols - 1; i >= 1; i-- {
		send(c.HWND, co.LVM_DELETECOLUMN, uintptr(i), 0)
	}
	for i := 1; i < len(headers); i++ {
		c.insertColumn(i, headers[i])
	}
	c.ncols, c.columns = max(len(headers), 1), widths
}

// relist applies new columns and their widths at the current DPI.
func (p *page) relist(c *control, headers []string, widths []int) {
	if c.ncols == len(headers) && slices.Equal(c.columns, widths) {
		return
	}
	c.setColumns(headers, widths)
	_, _, dpi := p.clientDIP()
	p.place(c, dpi)
}

// setCell updates one cell in place, e.g. while a review field is typed.
func (c *control) setCell(row, col int, s string) {
	item := win.LVITEM{Mask: co.LVIF_TEXT, IItem: int32(row), ISubItem: int32(col)}
	buf, _ := windows.UTF16FromString(strings.ReplaceAll(s, "\n", " "))
	item.SetPszText(buf)
	send(c.HWND, co.LVM_SETITEMTEXT, uintptr(row), uintptr(unsafe.Pointer(&item)))
	runtime.KeepAlive(&item)
}

// loading clears a list and shows a loading placeholder until rows arrive.
func (c *control) loading(clear bool) {
	c.empty = listLoading
	if clear {
		c.rows(nil, -1)
	} else {
		c.InvalidateRect(nil, true)
	}
}

// failed shows an error as the list placeholder.
func (c *control) failed(err error) {
	c.empty = friendlyErrorKO("", err)
	c.InvalidateRect(nil, true)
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

// customDraw paints list rows with the app palette. Lists with column tones,
// row tints or cell colors also paint each cell (CDRF_NOTIFYSUBITEMDRAW).
func (c *control) customDraw(a *app, d *listDraw) uintptr {
	switch d.stage {
	case 1: // CDDS_PREPAINT
		return 0x20 // CDRF_NOTIFYITEMDRAW
	case 0x10001: // CDDS_ITEMPREPAINT
		c.cellColors(d, -1)
		if c.columnTone != nil || c.rowTint != nil || c.cellInk != nil {
			return 0x20 | 0x2 // CDRF_NOTIFYSUBITEMDRAW | CDRF_NEWFONT
		}
		return 0x2 // CDRF_NEWFONT
	case 0x30001: // CDDS_SUBITEM | CDDS_ITEMPREPAINT
		font := a.font
		if c.cellColors(d, int(d.subItem)) {
			if f := a.fontFor(fontBodyBold, a.mainDPI()); f != 0 {
				font = f
			}
		}
		if font != 0 {
			d.hdc.SelectObjectFont(font)
		}
		return 0x2 // CDRF_NEWFONT
	}
	return 0
}

// cellColors sets the colors of a row, or of one cell when col >= 0, and
// reports whether the cell is bold.
func (c *control) cellColors(d *listDraw, col int) bool {
	row := int(d.item)
	text, bkg := body, white
	if c.rowTint != nil && c.rowTint(row) {
		bkg = paleTint
	}
	if send(c.HWND, co.LVM_GETITEMSTATE, d.item, uintptr(co.LVIS_SELECTED)) != 0 {
		d.state &^= 0x1 | 0x10 // CDIS_SELECTED, CDIS_FOCUS
		text, bkg = ink, pale
	}
	bold := false
	if col >= 0 {
		if col < len(c.columnTone) && c.columnTone[col] != 0 {
			text = c.columnTone[col]
		}
		if c.cellInk != nil {
			if rgb, b := c.cellInk(row, col); rgb != 0 {
				text, bold = rgb, b
			}
		}
	}
	d.text, d.bkg = color(text), color(bkg)
	return bold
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
func (c *control) syncScroll(lineH int32, dpi int) {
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
	c.formatRect(dpi)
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
