package credstore

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protect(data []byte, _ *protectedRecord) (protectedRecord, error) {
	sealed, err := dpapi(data, true)
	return protectedRecord{Protection: "dpapi", Data: sealed}, err
}

func unprotect(record protectedRecord) ([]byte, error) {
	if record.Protection != "dpapi" || len(record.Data) == 0 {
		return nil, errProtection
	}
	return dpapi(record.Data, false)
}

func dpapi(data []byte, seal bool) ([]byte, error) {
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	flags := uint32(windows.CRYPTPROTECT_UI_FORBIDDEN)
	var err error
	if seal {
		err = windows.CryptProtectData(&input, nil, nil, 0, nil, flags, &output)
	} else {
		err = windows.CryptUnprotectData(&input, nil, nil, 0, nil, flags, &output)
	}
	runtime.KeepAlive(data)
	if err != nil {
		return nil, errProtection
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(output.Data))))
	content := unsafe.Slice(output.Data, output.Size)
	defer clear(content)
	return append([]byte(nil), content...), nil
}

func forgetProtection(protectedRecord) error { return nil }
