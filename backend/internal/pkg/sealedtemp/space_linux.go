package sealedtemp

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func hasSpace(f *os.File, required int64) bool {
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &fs) != nil || fs.Bsize <= 0 {
		return false
	}
	// Preallocating a memory-backed temp directory would consume the memory
	// this pool is supposed to release.
	switch uint32(fs.Type) {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return false
	}
	return uint64(fs.Bavail) >= (uint64(required)+uint64(fs.Bsize)-1)/uint64(fs.Bsize)
}

func reserveSpace(f *os.File, size, floor, pending int64) error {
	if !hasSpace(f, size+floor+pending) {
		return errCapacity
	}
	if err := syscall.Fallocate(int(f.Fd()), 0, 0, size); err != nil {
		return err
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &stat); err != nil {
		return err
	}
	if stat.Blocks*512 < size || !hasSpace(f, floor) {
		return errCapacity
	}
	return nil
}
