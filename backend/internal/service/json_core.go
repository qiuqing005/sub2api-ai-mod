package service

import "sync/atomic"

const nativeJSONMin = 64 << 10

var nativeScanHits, nativeDecodeHits, nativeDecodeFallbacks atomic.Uint64

func nativeCoreEnabled() bool {
	return nativeCoreReady && extensionEnabled(extRustCore)
}
