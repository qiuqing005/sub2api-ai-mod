//go:build !linux

package sealedtemp

import "os"

func reserveSpace(*os.File, int64, int64, int64) error { return errCapacity }
