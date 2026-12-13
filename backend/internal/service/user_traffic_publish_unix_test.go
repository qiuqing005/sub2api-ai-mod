//go:build !windows

package service

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func assertPrivateTrafficFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}
