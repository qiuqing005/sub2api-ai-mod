//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type updateServiceCacheStub struct {
	data string
}

func (s *updateServiceCacheStub) GetUpdateInfo(context.Context) (string, error) {
	if s.data == "" {
		return "", errors.New("cache miss")
	}
	return s.data, nil
}

func (s *updateServiceCacheStub) SetUpdateInfo(_ context.Context, data string, _ time.Duration) error {
	s.data = data
	return nil
}

type updateServiceGitHubClientStub struct {
	release        *GitHubRelease
	recentReleases []*GitHubRelease
	recentErr      error
	latestRepo     string
	recentRepo     string
	downloadURL    string
}

func (s *updateServiceGitHubClientStub) FetchLatestRelease(_ context.Context, repo string) (*GitHubRelease, error) {
	s.latestRepo = repo
	return s.release, nil
}

func (s *updateServiceGitHubClientStub) FetchRecentReleases(_ context.Context, repo string, _ int) ([]*GitHubRelease, error) {
	s.recentRepo = repo
	return s.recentReleases, s.recentErr
}

var errDownloadIntercepted = errors.New("download intercepted")

func (s *updateServiceGitHubClientStub) DownloadFile(_ context.Context, url, _ string, _ int64) error {
	s.downloadURL = url
	return errDownloadIntercepted
}

func (s *updateServiceGitHubClientStub) FetchChecksumFile(context.Context, string) ([]byte, error) {
	panic("FetchChecksumFile should not be called when no update is available")
}

func TestUpdateServicePerformUpdateNoUpdateReturnsSentinel(t *testing.T) {
	svc := NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{
			release: testForkRelease("0.1.132"),
		},
		"0.1.132",
		"release",
	)

	err := svc.PerformUpdate(context.Background())

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoUpdateAvailable))
	require.ErrorIs(t, err, ErrNoUpdateAvailable)
}

func testForkRelease(v string) *GitHubRelease {
	const root = "https://github.com/qiuqing005/sub2api-ai-mod/releases"
	name := fmt.Sprintf("sub2api_%s_%s_%s.tar.gz", v, runtime.GOOS, runtime.GOARCH)
	return &GitHubRelease{
		TagName: "v" + v, HTMLURL: root + "/tag/v" + v,
		Assets: []GitHubAsset{{Name: name, BrowserDownloadURL: root + "/download/v" + v + "/" + name, Size: 1024}},
	}
}

func newRollbackTestService(current string, releases []*GitHubRelease) *UpdateService {
	for _, r := range releases {
		fixture := testForkRelease(strings.TrimPrefix(r.TagName, "v"))
		r.HTMLURL, r.Assets = fixture.HTMLURL, fixture.Assets
	}
	return NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{recentReleases: releases},
		current,
		"release",
	)
}

func TestUpdateServiceListRollbackVersionsFiltersAndCaps(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.148", PublishedAt: "2026-07-09T00:00:00Z"},                       // newer than current: excluded
		{TagName: "v0.1.147", PublishedAt: "2026-07-08T00:00:00Z"},                       // current: excluded
		{TagName: "v0.1.146-rc1", PublishedAt: "2026-07-07T12:00:00Z", Prerelease: true}, // prerelease: excluded
		{TagName: "v0.1.146", PublishedAt: "2026-07-07T00:00:00Z"},
		{TagName: "v0.1.145", PublishedAt: "2026-07-06T00:00:00Z", Draft: true}, // draft: excluded
		{TagName: "v0.1.144", PublishedAt: "2026-07-05T00:00:00Z"},
		{TagName: "v0.1.144", PublishedAt: "2026-07-05T00:00:00Z"}, // duplicate: excluded
		{TagName: "v0.1.143", PublishedAt: "2026-07-04T00:00:00Z"},
		{TagName: "v0.1.142", PublishedAt: "2026-07-03T00:00:00Z"}, // beyond cap of 3: excluded
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "0.1.146", versions[0].Version)
	require.Equal(t, "0.1.144", versions[1].Version)
	require.Equal(t, "0.1.143", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsSortsUnorderedInput(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.144"},
		{TagName: "v0.1.146"},
		{TagName: "v0.1.145"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "0.1.146", versions[0].Version)
	require.Equal(t, "0.1.145", versions[1].Version)
	require.Equal(t, "0.1.144", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsEmptyWhenNoneOlder(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.147"},
		{TagName: "v0.1.148"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Empty(t, versions)
}

func TestUpdateServiceListRollbackVersionsPropagatesFetchError(t *testing.T) {
	svc := NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{recentErr: errors.New("github unavailable")},
		"0.1.147",
		"release",
	)

	_, err := svc.ListRollbackVersions(context.Background())

	require.Error(t, err)
	require.Contains(t, err.Error(), "github unavailable")
}

func TestUpdateServiceRollbackToVersionRejectsDisallowedTargets(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.148"},
		{TagName: "v0.1.147"},
		{TagName: "v0.1.146"},
		{TagName: "v0.1.145"},
		{TagName: "v0.1.144"},
		{TagName: "v0.1.143"},
		{TagName: "v0.1.142"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	for _, target := range []string{
		"",         // empty
		"0.1.147",  // current version
		"v0.1.147", // current version with prefix
		"0.1.148",  // newer than current
		"0.1.142",  // older than the 3 most recent
		"9.9.9",    // nonexistent
	} {
		err := svc.RollbackToVersion(context.Background(), target)
		require.ErrorIs(t, err, ErrRollbackVersionNotAllowed, "target %q should be rejected", target)
	}
}

func TestUpdateServiceRollbackToVersionAcceptsVPrefix(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.147"},
		{TagName: "v0.1.146"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	err := svc.RollbackToVersion(context.Background(), "v0.1.146")

	require.ErrorIs(t, err, errDownloadIntercepted)
}

func TestCompareVersionsForkRevisions(t *testing.T) {
	for _, pair := range [][2]string{
		{"0.2.29", "0.2.29-q1"}, {"v0.2.29-q3", "0.2.29-q4"},
		{"0.2.29-q9", "0.2.29-q10"}, {"0.2.29-q100", "0.2.30-q1"},
		{"0.2.99-q10", "0.3.0"}, {"0.99.99-q1", "1.0.0-q1"},
	} {
		require.Equal(t, -1, compareVersions(pair[0], pair[1]))
		require.Equal(t, 1, compareVersions(pair[1], pair[0]))
	}
	require.Zero(t, compareVersions("v0.2.29-q5", "0.2.29-q5"))
}

func TestUpdateServiceForkUpdateCacheAndRollback(t *testing.T) {
	ctx := context.Background()
	cache := &updateServiceCacheStub{}
	old, err := json.Marshal(map[string]any{
		"timestamp": time.Now().Unix(), "latest": "9.9.9",
		"release_info": ReleaseInfo{HTMLURL: "https://github.com/Wei-Shaw/sub2api/releases/tag/v9.9.9"},
	})
	require.NoError(t, err)
	cache.data = string(old)
	client := &updateServiceGitHubClientStub{release: testForkRelease("0.2.29-q10")}
	svc := NewUpdateService(cache, client, "0.2.29-q5", "release")
	info, err := svc.CheckUpdate(ctx, false)
	require.NoError(t, err)
	require.False(t, info.Cached)
	require.True(t, info.HasUpdate)
	require.Equal(t, "0.2.29-q10", info.LatestVersion)
	require.Equal(t, "qiuqing005/sub2api-ai-mod", client.latestRepo)
	require.ErrorIs(t, svc.PerformUpdate(ctx), errDownloadIntercepted)
	require.Equal(t, client.release.Assets[0].BrowserDownloadURL, client.downloadURL)
	updated := NewUpdateService(cache, client, "0.2.29-q10", "release")
	cached, err := updated.CheckUpdate(ctx, false)
	require.NoError(t, err)
	require.True(t, cached.Cached)
	require.False(t, cached.HasUpdate)
	missing := testForkRelease("0.2.29-q9")
	missing.Assets = nil
	wrong := testForkRelease("0.2.29-q8")
	wrong.Assets[0].BrowserDownloadURL = testForkRelease("0.2.29-q7").Assets[0].BrowserDownloadURL
	client.recentReleases = []*GitHubRelease{nil, missing, wrong, client.release,
		testForkRelease("0.2.29-q3"), testForkRelease("0.2.29-q4"), testForkRelease("0.2.29-q5")}
	versions, err := updated.ListRollbackVersions(ctx)
	require.NoError(t, err)
	require.Equal(t, "qiuqing005/sub2api-ai-mod", client.recentRepo)
	require.Len(t, versions, 3)
	require.Equal(t, "0.2.29-q5", versions[0].Version)
	require.Equal(t, "0.2.29-q4", versions[1].Version)
	require.ErrorIs(t, updated.RollbackToVersion(ctx, "v0.2.29-q4"), errDownloadIntercepted)
	require.Equal(t, testForkRelease("0.2.29-q4").Assets[0].BrowserDownloadURL, client.downloadURL)
}

func TestUpdateServiceRejectsForeignOrInvalidReleases(t *testing.T) {
	for _, change := range []func(*GitHubRelease){
		func(r *GitHubRelease) { r.HTMLURL = "https://github.com/Wei-Shaw/sub2api/releases/tag/" + r.TagName },
		func(r *GitHubRelease) { r.Prerelease = true },
		func(r *GitHubRelease) { r.Draft = true },
		func(r *GitHubRelease) { r.TagName = "v0.2.29-q5/extra" },
		func(r *GitHubRelease) { r.Assets[0].Name += ".sig" },
		func(r *GitHubRelease) { r.Assets[0].BrowserDownloadURL += "?x=1" },
		func(r *GitHubRelease) { r.Assets[0].Size = maxDownloadSize + 1 },
		func(r *GitHubRelease) { r.Assets = append(r.Assets, r.Assets[0]) },
		func(r *GitHubRelease) {
			r.Assets[0].BrowserDownloadURL = strings.Replace(r.Assets[0].BrowserDownloadURL,
				"qiuqing005/sub2api-ai-mod", "Wei-Shaw/sub2api", 1)
		},
	} {
		r := testForkRelease("0.2.29-q5")
		change(r)
		client := &updateServiceGitHubClientStub{release: r, recentReleases: []*GitHubRelease{r}}
		cache := &updateServiceCacheStub{}
		svc := NewUpdateService(cache, client, "0.2.29-q4", "release")
		info, err := svc.CheckUpdate(context.Background(), true)
		require.NoError(t, err)
		require.NotEmpty(t, info.Warning)
		require.False(t, info.HasUpdate)
		err = svc.PerformUpdate(context.Background())
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNoUpdateAvailable)
		require.Empty(t, cache.data)
		versions, err := NewUpdateService(cache, client, "0.2.29-q6", "release").ListRollbackVersions(context.Background())
		require.NoError(t, err)
		require.Empty(t, versions)
		require.Empty(t, client.downloadURL)
	}
}

func TestUpdateServicePendingRestartPreventsSecondSwap(t *testing.T) {
	client := &updateServiceGitHubClientStub{}
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "0.2.29-q5", "release")
	target := "0.2.29-q4"
	svc.pendingVersion.Store(&target)
	ctx := context.Background()
	info, err := svc.CheckUpdate(ctx, true)
	require.NoError(t, err)
	require.True(t, info.PendingRestart)
	require.Equal(t, target, info.PendingVersion)
	require.ErrorIs(t, svc.PerformUpdate(ctx), ErrUpdatePendingRestart)
	require.ErrorIs(t, svc.RollbackToVersion(ctx, "0.2.29-q3"), ErrUpdatePendingRestart)
	require.ErrorIs(t, svc.Rollback(), ErrUpdatePendingRestart)
	require.ErrorIs(t, svc.applyReleaseAssets(ctx, target, nil), ErrUpdatePendingRestart)
	require.Empty(t, client.latestRepo)
	require.Empty(t, client.recentRepo)
	require.Empty(t, client.downloadURL)
}
