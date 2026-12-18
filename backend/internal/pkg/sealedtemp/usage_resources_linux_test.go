package sealedtemp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsageResourcesDiskLeases(t *testing.T) {
	const mib = int64(1 << 20)
	p := testPool(t, Config{Base: mib, Extra: mib, Preallocate: true})
	waitState(t, p, "ready")
	check := func(wantUsed, wantLimit int64) {
		t.Helper()
		used, limit := p.usageBytes()
		require.Equal(t, p.stats().Used, used)
		require.Equal(t, wantUsed, used)
		require.Equal(t, wantLimit, limit)
	}
	check(0, 2*mib)

	// A full MiB plus GCM tags needs a private 4 KiB tail.
	f, err := p.open(mib)
	require.NoError(t, err)
	defer f.Close()
	check(mib+4096, 2*mib)
	p.configure(Config{Base: mib, Preallocate: true})
	check(mib+4096, mib)
	require.NoError(t, f.Close())
	check(0, mib)
}
