package ui

import (
	"fmt"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"

	platform "sinsulhardworker/internal/platform/windows"
)

// A stored credential never enters the edit buffer, even as placeholder text.
type secretField struct {
	input, status    *control
	key              string
	length           int
	clearing, linked bool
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
