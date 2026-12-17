//go:build rustcore && cgo

package service

/*
#cgo LDFLAGS: ${SRCDIR}/../../bin/libsub2json.a -ldl -lpthread -lm
#include <stdint.h>
uint32_t sub2_json_abi(void);
int sub2_no_unicode(const uint8_t*, size_t);
size_t sub2_unquote(const uint8_t*, size_t, uint8_t*, size_t);
*/
import "C"

import (
	"bytes"
	"unsafe"
)

// Link the optional codec into the binary. Never load a user-selected .so.
var nativeCoreReady = checkNativeCore()

func checkNativeCore() bool {
	if C.sub2_json_abi() != 1 || scanNative([]byte(`\u0061`)) || !scanNative([]byte(`a\nb`)) {
		return false
	}
	var dst [8]byte
	n, ok := nativeUnquote([]byte(`"a\nb"`), dst[:])
	return ok && bytes.Equal(dst[:n], []byte("a\nb"))
}

func scanNative(data []byte) bool {
	return len(data) > 0 && C.sub2_no_unicode((*C.uint8_t)(unsafe.Pointer(&data[0])), C.size_t(len(data))) == 1
}

func nativeNoUnicode(data []byte) bool {
	if !scanNative(data) {
		return false
	}
	nativeScanHits.Add(1)
	return true
}

func nativeUnquote(quoted, out []byte) (int, bool) {
	if len(quoted) < 2 || len(out) < len(quoted)-2 || len(out) == 0 {
		return 0, false
	}
	n := C.sub2_unquote((*C.uint8_t)(unsafe.Pointer(&quoted[0])), C.size_t(len(quoted)),
		(*C.uint8_t)(unsafe.Pointer(&out[0])), C.size_t(len(out)))
	if n > C.size_t(len(quoted)-2) {
		return 0, false
	}
	return int(n), true
}
