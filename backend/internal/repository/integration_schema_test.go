package repository

import (
	"crypto/rand"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func newIntegrationSchema(t *testing.T) string {
	t.Helper()
	var suffix [8]byte
	_, err := rand.Read(suffix[:])
	require.NoError(t, err)
	return fmt.Sprintf("sub2api_it_%x", suffix)
}
