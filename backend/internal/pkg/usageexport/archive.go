package usageexport

import (
	"bytes"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
)

const exportSpillThreshold = 2 << 20

// Bound the actual CSV.gz / XLSX bytes, including the final archive trailer.
// A failed initial spill keeps its complete in-memory prefix. A later write
// failure must abort the job instead of publishing an incomplete export.
type archiveBuffer struct {
	mem         bytes.Buffer
	file        *sealedtemp.File
	size, limit int64
	spill       bool
}

func (b *archiveBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > b.limit-b.size {
		return 0, ErrOutputLimitExceeded
	}
	if b.spill && b.size+int64(len(p)) > exportSpillThreshold {
		b.spill = false
		if file, err := sealedtemp.New(b.limit); err == nil {
			if _, err := file.Write(b.mem.Bytes()); err == nil {
				b.file = file
				b.mem = bytes.Buffer{}
			} else {
				_ = file.Close()
			}
		}
	}
	var n int
	var err error
	if b.file == nil {
		n, err = b.mem.Write(p)
	} else {
		n, err = b.file.Write(p)
	}
	b.size += int64(n)
	return n, err
}

func (b *archiveBuffer) CurrentSize() int64 { return b.size }

func (b *archiveBuffer) bytes() ([]byte, error) {
	if b.file != nil {
		// The repository accepts a single bytea parameter. Materialize only
		// once, at the exact final length, after the last row has been written.
		return b.file.Bytes()
	}
	return b.mem.Bytes(), nil
}

func (b *archiveBuffer) Discard() {
	_ = b.file.Close()
	b.file = nil
	b.mem = bytes.Buffer{}
}
