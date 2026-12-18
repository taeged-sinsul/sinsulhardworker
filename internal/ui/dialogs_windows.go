package ui

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
)

// question is a three-way choice with explicit button labels. yes and no
// answer co.ID_YES and co.ID_NO; the dialog always offers 취소 (co.ID_CANCEL).
type question struct {
	instruction, content string // task dialog text
	yes, no              string // button labels
	fallback             string // message box text when task dialogs are unavailable
}

// taskDialogProc is looked up without windigo, which panics when the loaded
// comctl32 predates task dialogs (no common controls v6 manifest).
var taskDialogProc = windows.NewLazySystemDLL("comctl32.dll").NewProc("TaskDialogIndirect")

// choose asks q and returns co.ID_YES, co.ID_NO or co.ID_CANCEL. Tests answer
// through a.dialog with q.fallback. It returns co.ID_CANCEL when nobody can
// answer.
func (a *app) choose(q question) co.ID {
	if a.dialog != nil {
		return a.dialog(q.fallback, co.MB_YESNOCANCEL)
	}
	if !a.main.IsWindowVisible() || a.main.IsIconic() {
		return co.ID_CANCEL
	}
	if id, ok := a.taskDialog(q); ok {
		return id
	}
	id, _ := a.main.MessageBox(q.fallback, "SinsulHardWorker", co.MB_YESNOCANCEL|co.MB_ICONQUESTION)
	return id
}

// taskDialog shows q as a task dialog with command buttons. ok is false when
// task dialogs are unavailable, so the caller falls back to a message box.
func (a *app) taskDialog(q question) (id co.ID, ok bool) {
	if taskDialogProc.Find() != nil {
		return 0, false
	}
	defer func() {
		if recover() != nil {
			id, ok = 0, false
		}
	}()
	id, err := win.TaskDialogIndirect(&win.TASKDIALOGCONFIG{
		HwndParent:      a.main,
		HInstance:       a.instance,
		Flags:           co.TDF_ALLOW_DIALOG_CANCELLATION | co.TDF_POSITION_RELATIVE_TO_WINDOW,
		CommonButtons:   co.TDCBF_CANCEL,
		WindowTitle:     "SinsulHardWorker",
		MainInstruction: q.instruction,
		Content:         q.content,
		Buttons: []win.TASKDIALOG_BUTTON{
			{Id: co.ID_YES, Text: q.yes},
			{Id: co.ID_NO, Text: q.no},
		},
		DefaultButtonId: uint16(co.ID_YES),
	})
	if err != nil || id == 0 {
		return 0, false
	}
	return id, true
}

var (
	comdlg32         = windows.NewLazySystemDLL("comdlg32.dll")
	getOpenFileName  = comdlg32.NewProc("GetOpenFileNameW")
	ole32            = windows.NewLazySystemDLL("ole32.dll")
	coCreateInstance = ole32.NewProc("CoCreateInstance")
	shCreateItem     = windows.NewLazySystemDLL("shell32.dll").NewProc("SHCreateItemFromParsingName")
)

// OPENFILENAMEW.
type openFileName struct {
	structSize    uint32
	owner         win.HWND
	instance      uintptr
	filter        *uint16
	customFilter  *uint16
	maxCustFilter uint32
	filterIndex   uint32
	file          *uint16
	maxFile       uint32
	fileTitle     *uint16
	maxFileTitle  uint32
	initialDir    *uint16
	title         *uint16
	flags         uint32
	fileOffset    uint16
	fileExtension uint16
	defExt        *uint16
	custData      uintptr
	hook          uintptr
	templateName  *uint16
	reserved      uintptr
	reserved2     uint32
	flagsEx       uint32
}

// pickFile shows the Windows open dialog. filter alternates description and
// pattern, e.g. "엑셀 통합 문서 (*.xlsx)", "*.xlsx". It returns "" on cancel.
func (a *app) pickFile(title, current string, filter ...string) string {
	var spec []uint16
	for _, s := range append(filter, "모든 파일 (*.*)", "*.*") {
		u, _ := windows.UTF16FromString(s)
		spec = append(spec, u...)
	}
	spec = append(spec, 0)
	buf := make([]uint16, 32768)
	dir := ""
	if current != "" {
		if info, err := os.Stat(current); err == nil && info.IsDir() {
			dir = current
		} else {
			dir = filepath.Dir(current)
			copy(buf[:len(buf)-1], windows.StringToUTF16(filepath.Base(current)))
		}
	}
	t, _ := windows.UTF16PtrFromString(title)
	ofn := openFileName{owner: a.main, filter: &spec[0], filterIndex: 1, file: &buf[0], maxFile: uint32(len(buf)), title: t,
		// OFN_HIDEREADONLY | OFN_NOCHANGEDIR | OFN_PATHMUSTEXIST | OFN_FILEMUSTEXIST | OFN_EXPLORER | OFN_DONTADDTORECENT
		flags: 0x4 | 0x8 | 0x800 | 0x1000 | 0x80000 | 0x02000000}
	if dir != "" {
		ofn.initialDir, _ = windows.UTF16PtrFromString(dir)
	}
	ofn.structSize = uint32(unsafe.Sizeof(ofn))
	ok, _, _ := getOpenFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

// comObject is a COM interface pointer.
type comObject struct{ vtbl *[32]uintptr }

func (o *comObject) call(method int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(o.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return r
}
func (o *comObject) release() { o.call(2) }

var (
	clsidFileOpenDialog = windows.GUID{Data1: 0xdc1c5a9c, Data2: 0xe88a, Data3: 0x4dde, Data4: [8]byte{0xa5, 0xa1, 0x60, 0xf8, 0x2a, 0x20, 0xae, 0xf7}}
	iidFileOpenDialog   = windows.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
	iidShellItem        = windows.GUID{Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee, Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
)

// IFileDialog vtable slots.
const (
	fdShow       = 3
	fdSetOptions = 9
	fdGetOptions = 10
	fdSetFolder  = 12
	fdSetTitle   = 17
	fdGetResult  = 20
	siDisplay    = 5 // IShellItem::GetDisplayName
)

// pickFolder shows the Windows folder picker and returns "" on cancel.
func (a *app) pickFolder(title, current string) string {
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil {
		defer windows.CoUninitialize()
	}
	var dlg *comObject
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0, 1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidFileOpenDialog)), uintptr(unsafe.Pointer(&dlg)))
	if hr != 0 || dlg == nil {
		a.warn(ko("폴더 선택 창을 열 수 없습니다. 경로를 직접 입력해 주세요."))
		return ""
	}
	defer dlg.release()
	var options uint32
	dlg.call(fdGetOptions, uintptr(unsafe.Pointer(&options)))
	// FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_NOCHANGEDIR
	dlg.call(fdSetOptions, uintptr(options|0x20|0x40|0x800|0x8))
	t, _ := windows.UTF16PtrFromString(title)
	dlg.call(fdSetTitle, uintptr(unsafe.Pointer(t)))
	if info, err := os.Stat(current); current != "" && err == nil && info.IsDir() {
		p, _ := windows.UTF16PtrFromString(current)
		var folder *comObject
		if hr, _, _ := shCreateItem.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&iidShellItem)), uintptr(unsafe.Pointer(&folder))); hr == 0 && folder != nil {
			dlg.call(fdSetFolder, uintptr(unsafe.Pointer(folder)))
			folder.release()
		}
	}
	if dlg.call(fdShow, uintptr(a.main)) != 0 {
		return "" // cancelled
	}
	var item *comObject
	if dlg.call(fdGetResult, uintptr(unsafe.Pointer(&item))) != 0 || item == nil {
		return ""
	}
	defer item.release()
	var name *uint16
	if item.call(siDisplay, 0x80058000, uintptr(unsafe.Pointer(&name))) != 0 || name == nil { // SIGDN_FILESYSPATH
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(name))
	return windows.UTF16PtrToString(name)
}
