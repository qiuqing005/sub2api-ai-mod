//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type snapshotMixedCandidateRecorder struct {
	AccountRepository
	group     *int64
	platforms []string
}

func (r *snapshotMixedCandidateRecorder) ListSchedulableByGroupIDForMixedGroup(context.Context, int64) ([]Account, error) {
	panic("snapshot must query configured candidates, including temporarily cooling accounts")
}

func (r *snapshotMixedCandidateRecorder) ListModelAvailabilityCandidates(_ context.Context, group *int64, platforms []string, _ bool) ([]Account, error) {
	r.group, r.platforms = group, platforms
	return nil, nil
}

func TestSnapshotMixedGroupRetainsCrossPlatformCandidatesWithoutWideningUngrouped(t *testing.T) {
	repo := &snapshotMixedCandidateRecorder{}
	s := &SchedulerSnapshotService{accountRepo: repo}
	_, err := s.loadAccountsFromDB(t.Context(), SchedulerBucket{GroupID: 14, Platform: PlatformOpenAI}, false)
	require.NoError(t, err)
	require.NotNil(t, repo.group)
	require.Equal(t, int64(14), *repo.group)
	require.Contains(t, repo.platforms, PlatformGemini)
	require.Contains(t, repo.platforms, PlatformOpenAI)
	_, err = s.loadAccountsFromDB(t.Context(), SchedulerBucket{Platform: PlatformOpenAI}, false)
	require.NoError(t, err)
	require.Nil(t, repo.group)
	require.Equal(t, []string{PlatformOpenAI}, repo.platforms)
}
