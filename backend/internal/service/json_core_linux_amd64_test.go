//go:build unit && rustcore && cgo

package service

import "testing"

func TestJSONCoreNativeBuild(t *testing.T) {
	if !nativeCoreReady {
		t.Fatal("Rust ABI or startup self-test failed")
	}
}
