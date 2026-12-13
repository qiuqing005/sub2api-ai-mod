//go:build linux

package usageexport

import (
	"bytes"
	"encoding/base64"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArchiveSpillPreservesBothFormats(t *testing.T) {
	for _, format := range []string{"csv", "xlsx"} {
		t.Run(format, func(t *testing.T) {
			build := func(spill bool) *Output {
				w, err := NewWriterWithSpill(format, 8<<20, spill)
				require.NoError(t, err)
				defer w.Discard()
				require.NoError(t, w.WriteHeader([]string{"data", "cost"}))
				rng := rand.New(rand.NewSource(47))
				sample := make([]byte, 3072)
				for i := 0; i < 900; i++ {
					_, _ = rng.Read(sample)
					require.NoError(t, w.WriteRow([]Cell{TextCell(base64.StdEncoding.EncodeToString(sample)), IntCell(int64(i))}))
				}
				var buf *archiveBuffer
				switch v := w.(type) {
				case *csvExportWriter:
					buf = v.archiveBuffer
				case *xlsxExportWriter:
					buf = v.archiveBuffer
				}
				require.Greater(t, w.CurrentSize(), int64(exportSpillThreshold))
				require.Equal(t, spill, buf.file != nil)
				if spill {
					require.Zero(t, buf.mem.Cap())
				}
				out, err := w.Close()
				require.NoError(t, err)
				require.Nil(t, buf.file)
				return out
			}
			want, got := build(false), build(true)
			require.Equal(t, want.RawSize, got.RawSize)
			require.Equal(t, want.Compressed, got.Compressed)
			require.True(t, bytes.Equal(want.Data, got.Data))
		})
	}
}

func TestArchiveSpillFailureAndCancel(t *testing.T) {
	prefix := make([]byte, exportSpillThreshold)
	for _, unavailable := range []bool{false, true} {
		b := &archiveBuffer{limit: 4 << 20, spill: true}
		if unavailable {
			t.Setenv("TMPDIR", t.TempDir()+"/missing")
		}
		_, err := b.Write(prefix)
		require.NoError(t, err)
		require.Nil(t, b.file)
		_, err = b.Write([]byte("end"))
		require.NoError(t, err)
		require.Equal(t, unavailable, b.file == nil)
		if unavailable {
			require.Equal(t, len(prefix)+3, b.mem.Len())
		}
		_, err = b.Write(prefix)
		require.ErrorIs(t, err, ErrOutputLimitExceeded)
		b.Discard()
		b.Discard()
		require.Nil(t, b.file)
		require.Zero(t, b.mem.Cap())
	}
}
