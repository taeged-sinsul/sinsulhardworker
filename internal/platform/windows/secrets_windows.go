package windows

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Protect uses current-user DPAPI with no interactive prompts.
func Protect(data []byte) ([]byte, error)   { return crypt(data, true) }
func Unprotect(blob []byte) ([]byte, error) { return crypt(blob, false) }
func crypt(data []byte, protect bool) ([]byte, error) {
	if len(data) == 0 || len(data) > 1<<24 {
		return nil, errors.New("invalid credential size")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return append([]byte(nil), buf...), nil
}
