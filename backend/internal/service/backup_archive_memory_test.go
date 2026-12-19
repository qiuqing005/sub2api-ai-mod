//go:build unit

package service

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type backupMemoryCloseError struct{ *os.File }

func (f backupMemoryCloseError) Close() error {
	return errors.Join(f.File.Close(), io.ErrClosedPipe)
}

func TestBackupMemorySplitOwnsOnlyNewParts(t *testing.T) {
	src := writeBackupArchiveFixture(t, []byte("abcdefgh"))
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	old := filepath.Join(dir, "sub2api-backup-part-old")
	require.NoError(t, os.WriteFile(old, []byte("keep"), 0o600))
	checkOld := func() {
		t.Helper()
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, files, 1)
		got, err := os.ReadFile(old)
		require.NoError(t, err)
		require.Equal(t, "keep", string(got))
	}

	// Stat advertises eight bytes, but only six remain: fail midway through part two.
	f, err := os.Open(src)
	require.NoError(t, err)
	_, err = f.Seek(2, io.SeekStart)
	require.NoError(t, err)
	parts, err := splitBackupArchive(f, 4)
	require.ErrorIs(t, err, io.EOF)
	require.ErrorContains(t, err, "write backup part 2")
	require.Nil(t, parts)
	checkOld()

	f, err = os.Open(src)
	require.NoError(t, err)
	parts, err = splitBackupArchive(backupMemoryCloseError{f}, 4)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Nil(t, parts)
	checkOld()

	parts, err = splitBackupFile(src, 3)
	require.NoError(t, err)
	require.Len(t, parts, 3)
	for i, part := range parts {
		require.Equal(t, dir, filepath.Dir(part.Path))
		data, err := os.ReadFile(part.Path)
		require.NoError(t, err)
		require.Equal(t, []string{"abc", "def", "gh"}[i], string(data))
		require.NoError(t, os.Remove(part.Path))
	}
	checkOld()
}
