//go:build linux

package sealedtemp

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSealedTempAnonymousBoundedRoundTrip(t *testing.T) {
	before := Snapshot().Used
	raw := bytes.Repeat([]byte("sensitive request input"), 8000)
	f, err := New(int64(len(raw)))
	require.NoError(t, err)
	defer f.Close()
	_, err = os.Stat(f.lease.private.Name())
	require.ErrorIs(t, err, os.ErrNotExist)
	for _, p := range [][]byte{raw[:3], raw[3 : blockSize+7], raw[blockSize+7:]} {
		n, err := f.Write(p)
		require.NoError(t, err)
		require.Equal(t, len(p), n)
	}
	_, err = f.Write([]byte{1})
	require.ErrorIs(t, err, errCapacity)
	got, err := f.Bytes()
	require.NoError(t, err)
	require.True(t, bytes.Equal(raw, got))
	_, err = f.Write([]byte{1})
	require.ErrorIs(t, err, os.ErrClosed)
	record := make([]byte, blockSize)
	_, err = f.lease.private.ReadAt(record, 0)
	require.NoError(t, err)
	require.False(t, bytes.Contains(record, raw[:40]))
	record[0] ^= 1
	_, err = f.lease.private.WriteAt(record[:1], 0)
	require.NoError(t, err)
	got, err = f.Bytes()
	require.Error(t, err)
	require.Nil(t, got)
	require.NoError(t, f.Close())
	require.NoError(t, f.Close())
	require.Equal(t, before, Snapshot().Used)
}

func TestSealedTempUnavailableReleasesReservation(t *testing.T) {
	before := Snapshot().Used
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	_, err := New(32 << 20)
	require.Error(t, err)
	_, err = New(4<<30 + 1)
	require.ErrorIs(t, err, errCapacity)
	require.Equal(t, before, Snapshot().Used)
}

func TestSealedTempFinishedStreamDoesNotRetainScratch(t *testing.T) {
	for _, n := range []int{0, 7, blockSize, blockSize + 1} {
		f, err := New(int64(n + 1))
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		want := bytes.Repeat([]byte{0x5c}, n)
		_, err = f.Write(want)
		require.NoError(t, err)
		require.NoError(t, f.Finish())
		require.Nil(t, f.buf)
		for range 2 {
			got, err := f.Bytes()
			require.NoError(t, err)
			require.Equal(t, want, got)
			require.Nil(t, f.buf)
		}
	}
}
