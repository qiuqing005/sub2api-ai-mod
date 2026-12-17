//go:build !rustcore || !linux || !amd64 || !cgo

package service

const nativeCoreReady = false

func nativeNoUnicode([]byte) bool              { return false }
func nativeUnquote([]byte, []byte) (int, bool) { return 0, false }
