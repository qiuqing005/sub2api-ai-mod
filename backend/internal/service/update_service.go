package service

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/sysutil"
)

var (
	ErrNoUpdateAvailable         = infraerrors.Conflict("ALREADY_UP_TO_DATE", "no update available; current version is latest")
	ErrUpdatePendingRestart      = infraerrors.Conflict("UPDATE_PENDING_RESTART", "restart the service before another update or rollback")
	ErrRollbackVersionNotAllowed = infraerrors.BadRequest("ROLLBACK_VERSION_NOT_ALLOWED", "version is not in the allowed rollback list")
)

const (
	updateCacheTTL = 1200 // 20 minutes
	githubRepo     = "qiuqing005/sub2api-ai-mod"
	releasesURL    = "https://github.com/" + githubRepo + "/releases"

	// Security: max download size (500MB)
	maxDownloadSize = 500 * 1024 * 1024

	// Rollback: expose at most the 3 most recent versions older than current
	maxRollbackVersions = 3
	// Fetch a few extra releases so filtering (current/newer/prerelease) still leaves enough candidates
	rollbackFetchPageSize = 15
)

// Bound each component so it can also be compared on 32-bit builds.
var releaseVersionPattern = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}(-q[1-9][0-9]{0,8})?$`)

// UpdateCache defines cache operations for update service
type UpdateCache interface {
	GetUpdateInfo(ctx context.Context) (string, error)
	SetUpdateInfo(ctx context.Context, data string, ttl time.Duration) error
}

// GitHubReleaseClient 获取 GitHub release 信息的接口
type GitHubReleaseClient interface {
	FetchLatestRelease(ctx context.Context, repo string) (*GitHubRelease, error)
	FetchRecentReleases(ctx context.Context, repo string, perPage int) ([]*GitHubRelease, error)
	DownloadFile(ctx context.Context, url, dest string, maxSize int64) error
	FetchChecksumFile(ctx context.Context, url string) ([]byte, error)
}

// UpdateService handles software updates
type UpdateService struct {
	cache          UpdateCache
	githubClient   GitHubReleaseClient
	currentVersion string
	buildType      string // "source" for manual builds, "release" for CI builds
	installMu      sync.Mutex
	pendingVersion atomic.Pointer[string] // non-nil after replacement, until this process exits
	pendingPath    string                 // guarded by installMu; only the installer can undo this replacement

	// Optional test seams; nil uses production sysutil implementations.
	executablePathFn func() (string, error)
	verifyBinaryFn   func(ctx context.Context, path string) error
}

// NewUpdateService creates a new UpdateService
func NewUpdateService(cache UpdateCache, githubClient GitHubReleaseClient, version, buildType string) *UpdateService {
	return &UpdateService{
		cache:          cache,
		githubClient:   githubClient,
		currentVersion: version,
		buildType:      buildType,
	}
}

// UpdateInfo contains update information
type UpdateInfo struct {
	CurrentVersion string       `json:"current_version"`
	LatestVersion  string       `json:"latest_version"`
	HasUpdate      bool         `json:"has_update"`
	ReleaseInfo    *ReleaseInfo `json:"release_info,omitempty"`
	Cached         bool         `json:"cached"`
	Warning        string       `json:"warning,omitempty"`
	BuildType      string       `json:"build_type"` // "source" or "release"
	PendingRestart bool         `json:"pending_restart,omitempty"`
	PendingVersion string       `json:"pending_version,omitempty"`
}

// ReleaseInfo contains GitHub release details
type ReleaseInfo struct {
	Name        string  `json:"name"`
	Body        string  `json:"body"`
	PublishedAt string  `json:"published_at"`
	HTMLURL     string  `json:"html_url"`
	Assets      []Asset `json:"assets,omitempty"`
}

// Asset represents a release asset
type Asset struct {
	Name        string `json:"name"`
	DownloadURL string `json:"download_url"`
	Size        int64  `json:"size"`
}

// GitHubRelease represents GitHub API response
type GitHubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	PublishedAt string        `json:"published_at"`
	HTMLURL     string        `json:"html_url"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	Assets      []GitHubAsset `json:"assets"`
}

// RollbackVersion describes a release version the system can roll back to
type RollbackVersion struct {
	Version     string `json:"version"` // without "v" prefix, e.g. "0.1.146"
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
}

type GitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// CheckUpdate checks for available updates
func (s *UpdateService) CheckUpdate(ctx context.Context, force bool) (*UpdateInfo, error) {
	if pending := s.pendingVersion.Load(); pending != nil {
		return &UpdateInfo{CurrentVersion: s.currentVersion, LatestVersion: s.currentVersion,
			BuildType: s.buildType, PendingRestart: true, PendingVersion: *pending}, nil
	}
	// Try cache first
	if !force {
		if cached, err := s.getFromCache(ctx); err == nil && cached != nil {
			return cached, nil
		}
	}

	// Fetch from GitHub
	info, err := s.fetchLatestRelease(ctx)
	if err != nil {
		// Return cached on error
		if cached, cacheErr := s.getFromCache(ctx); cacheErr == nil && cached != nil {
			cached.Warning = "Using cached data: " + err.Error()
			return cached, nil
		}
		return &UpdateInfo{
			CurrentVersion: s.currentVersion,
			LatestVersion:  s.currentVersion,
			HasUpdate:      false,
			Warning:        err.Error(),
			BuildType:      s.buildType,
		}, nil
	}

	// Cache result
	s.saveToCache(ctx, info)
	return info, nil
}

// PerformUpdate downloads and applies the update
// Uses atomic file replacement pattern for safe in-place updates
func (s *UpdateService) PerformUpdate(ctx context.Context) error {
	if s.pendingVersion.Load() != nil {
		return ErrUpdatePendingRestart
	}
	// Installs need fresh data. An unavailable release must not be reported
	// as "already up to date" or fall back to an older cached binary.
	info, err := s.fetchLatestRelease(ctx)
	if err != nil {
		return err
	}
	s.saveToCache(ctx, info)
	if !info.HasUpdate || info.ReleaseInfo == nil {
		return ErrNoUpdateAvailable
	}

	return s.applyReleaseAssets(ctx, info.LatestVersion, info.ReleaseInfo.Assets)
}

// Pin both the repository and tag. A matching filename or github.com host
// alone could also refer to a different fork.
func platformAssets(version string, assets []Asset) (Asset, string, error) {
	if !releaseVersionPattern.MatchString(version) {
		return Asset{}, "", fmt.Errorf("invalid release version")
	}
	name := fmt.Sprintf("sub2api_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	prefix := releasesURL + "/download/v" + version + "/"
	var archive Asset
	var checksumURL string
	for _, asset := range assets {
		if asset.Name != name && asset.Name != "checksums.txt" {
			continue
		}
		if asset.DownloadURL != prefix+asset.Name {
			return Asset{}, "", fmt.Errorf("unexpected release URL for %s", asset.Name)
		}
		if asset.Name == name {
			if archive.Name != "" || asset.Size <= 0 || asset.Size > maxDownloadSize {
				return Asset{}, "", fmt.Errorf("invalid release archive for %s", version)
			}
			archive = asset
		} else {
			checksumURL = asset.DownloadURL
		}
	}
	if archive.Name == "" {
		return Asset{}, "", fmt.Errorf("no compatible release found for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return archive, checksumURL, nil
}

// Shared by upgrades and explicit rollbacks, including cached results.
func (s *UpdateService) applyReleaseAssets(ctx context.Context, version string, assets []Asset) error {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	if s.pendingVersion.Load() != nil {
		return ErrUpdatePendingRestart
	}
	archive, checksumURL, err := platformAssets(version, assets)
	if err != nil {
		return err
	}

	// Resolve canonical on-disk executable path (safe across multiple hot reloads on Linux
	// where /proc/self/exe would otherwise follow a renamed ".backup" inode).
	exePath, err := s.resolveExecutablePath()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	exeDir := filepath.Dir(exePath)

	// Create temp directory in the SAME directory as executable
	// This ensures os.Rename is atomic (same filesystem)
	tempDir, err := os.MkdirTemp(exeDir, ".sub2api-update-*")
	if err != nil {
		return fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	// Download archive
	archivePath := filepath.Join(tempDir, archive.Name)
	if err := s.githubClient.DownloadFile(ctx, archive.DownloadURL, archivePath, archive.Size); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	if st, err := os.Stat(archivePath); err != nil || st.Size() != archive.Size {
		return fmt.Errorf("incomplete release download")
	}

	// Verify checksum if available
	if checksumURL != "" {
		if err := s.verifyChecksum(ctx, archivePath, checksumURL); err != nil {
			return fmt.Errorf("checksum verification failed: %w", err)
		}
	}

	// Extract binary from archive (preserve .exe extension on Windows so preflight CreateProcess succeeds)
	extractedName := "sub2api"
	if runtime.GOOS == "windows" {
		extractedName = "sub2api.exe"
	}
	newBinaryPath := filepath.Join(tempDir, extractedName)
	if err := s.extractBinary(archivePath, newBinaryPath); err != nil {
		return fmt.Errorf("extraction failed: %w", err)
	}

	// Set executable permission before verification and replacement
	if err := os.Chmod(newBinaryPath, 0755); err != nil {
		return fmt.Errorf("chmod failed: %w", err)
	}

	// Verify executable format, CPU architecture, and runnable preflight check
	// BEFORE touching the active binary on disk.
	if err := s.verifyBinary(ctx, newBinaryPath); err != nil {
		return fmt.Errorf("binary verification failed: %w", err)
	}

	// Atomic replacement using rename pattern:
	// 1. Rename current -> backup (atomic on Unix)
	// 2. Rename new -> current (atomic on Unix, same filesystem)
	// If step 2 fails, restore backup
	backupPath := exePath + ".backup"

	// Remove old backup if exists; if locked by a retiring process (e.g. on Windows), move it aside.
	if removeErr := os.Remove(backupPath); removeErr != nil && !os.IsNotExist(removeErr) {
		_ = os.Rename(backupPath, fmt.Sprintf("%s.old.%d", backupPath, time.Now().UnixNano()))
	}

	// Step 1: Move current binary to backup
	if err := os.Rename(exePath, backupPath); err != nil {
		return fmt.Errorf("backup failed: %w", err)
	}

	// Step 2: Move new binary to target location (atomic, same filesystem)
	if err := os.Rename(newBinaryPath, exePath); err != nil {
		// Restore backup on failure
		if restoreErr := os.Rename(backupPath, exePath); restoreErr != nil {
			return fmt.Errorf("replace failed and restore failed: %w (restore error: %v)", err, restoreErr)
		}
		return fmt.Errorf("replace failed (restored backup): %w", err)
	}

	// On Linux os.Executable now resolves to the renamed backup.
	s.pendingPath = exePath
	s.pendingVersion.Store(&version)
	return nil
}

// Rollback restores the previous version
func (s *UpdateService) Rollback() error {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	if s.pendingVersion.Load() != nil && s.pendingPath == "" {
		return ErrUpdatePendingRestart
	}
	exePath, err := s.resolveExecutablePath()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	if s.pendingPath != "" && s.pendingPath != exePath {
		return ErrUpdatePendingRestart
	}

	backupFile := exePath + ".backup"
	if _, err := os.Stat(backupFile); os.IsNotExist(err) {
		return fmt.Errorf("no backup found")
	}

	if err := sysutil.VerifyBinaryForCurrentPlatform(backupFile); err != nil {
		return fmt.Errorf("backup binary verification failed: %w", err)
	}

	// Atomic two-step swap (also safe on platforms that disallow renaming directly over an open executable)
	stagingOld := exePath + ".rollback-old"
	_ = os.Remove(stagingOld)
	hadCurrent := false
	if _, statErr := os.Stat(exePath); statErr == nil {
		if err := os.Rename(exePath, stagingOld); err != nil {
			return fmt.Errorf("rollback staging failed: %w", err)
		}
		hadCurrent = true
	}

	if err := os.Rename(backupFile, exePath); err != nil {
		if hadCurrent {
			_ = os.Rename(stagingOld, exePath)
		}
		return fmt.Errorf("rollback failed: %w", err)
	}
	// Only a swap made by this worker has a known backup version. A backup
	// inherited from another process may be any older release.
	restoredVersion := ""
	if s.pendingPath != "" {
		restoredVersion = s.currentVersion
	}
	s.pendingPath = ""
	s.pendingVersion.Store(&restoredVersion)
	if hadCurrent {
		_ = os.Remove(stagingOld)
	}

	return nil
}

func (s *UpdateService) resolveExecutablePath() (string, error) {
	if s.executablePathFn != nil {
		return s.executablePathFn()
	}
	return sysutil.TargetExecutableFile("")
}

func (s *UpdateService) verifyBinary(ctx context.Context, path string) error {
	if s.verifyBinaryFn != nil {
		return s.verifyBinaryFn(ctx, path)
	}
	return sysutil.VerifyBinaryRunnable(ctx, path)
}

// ListRollbackVersions returns up to maxRollbackVersions release versions that are
// strictly older than the current version (the current version itself is excluded),
// newest first. Draft and prerelease entries are skipped.
func (s *UpdateService) ListRollbackVersions(ctx context.Context) ([]RollbackVersion, error) {
	releases, err := s.fetchRollbackCandidates(ctx)
	if err != nil {
		return nil, err
	}

	versions := make([]RollbackVersion, 0, len(releases))
	for _, r := range releases {
		versions = append(versions, RollbackVersion{
			Version:     strings.TrimPrefix(r.TagName, "v"),
			PublishedAt: r.PublishedAt,
			HTMLURL:     r.HTMLURL,
		})
	}
	return versions, nil
}

// RollbackToVersion downloads and installs a specific older version.
// The target must be one of the versions returned by ListRollbackVersions;
// anything else (including the current version) is rejected.
func (s *UpdateService) RollbackToVersion(ctx context.Context, version string) error {
	if s.pendingVersion.Load() != nil {
		return ErrUpdatePendingRestart
	}
	target := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if target == "" {
		return ErrRollbackVersionNotAllowed
	}

	releases, err := s.fetchRollbackCandidates(ctx)
	if err != nil {
		return err
	}

	var match *GitHubRelease
	for _, r := range releases {
		if strings.TrimPrefix(r.TagName, "v") == target {
			match = r
			break
		}
	}
	if match == nil {
		return ErrRollbackVersionNotAllowed
	}

	return s.applyReleaseAssets(ctx, target, match.assets())
}

func (r *GitHubRelease) assets() []Asset {
	assets := make([]Asset, 0, len(r.Assets))
	for _, a := range r.Assets {
		assets = append(assets, Asset{Name: a.Name, DownloadURL: a.BrowserDownloadURL, Size: a.Size})
	}
	return assets
}

func forkReleaseVersion(r *GitHubRelease) string {
	if r == nil || r.Draft || r.Prerelease || !strings.HasPrefix(r.TagName, "v") {
		return ""
	}
	v := strings.TrimPrefix(r.TagName, "v")
	if !releaseVersionPattern.MatchString(v) || r.HTMLURL != releasesURL+"/tag/"+r.TagName {
		return ""
	}
	return v
}

// fetchRollbackCandidates fetches recent releases and keeps the newest
// maxRollbackVersions entries strictly older than the current version.
func (s *UpdateService) fetchRollbackCandidates(ctx context.Context) ([]*GitHubRelease, error) {
	releases, err := s.githubClient.FetchRecentReleases(ctx, githubRepo, rollbackFetchPageSize)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(releases))
	candidates := make([]*GitHubRelease, 0, maxRollbackVersions)
	for _, r := range releases {
		v := forkReleaseVersion(r)
		if v == "" || seen[v] {
			continue
		}
		// Only versions strictly older than current (also excludes current itself)
		if compareVersions(v, s.currentVersion) >= 0 {
			continue
		}
		if _, _, err := platformAssets(v, r.assets()); err != nil {
			continue
		}
		seen[v] = true
		candidates = append(candidates, r)
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return compareVersions(
			strings.TrimPrefix(candidates[i].TagName, "v"),
			strings.TrimPrefix(candidates[j].TagName, "v"),
		) > 0
	})

	if len(candidates) > maxRollbackVersions {
		candidates = candidates[:maxRollbackVersions]
	}
	return candidates, nil
}

func (s *UpdateService) fetchLatestRelease(ctx context.Context) (*UpdateInfo, error) {
	release, err := s.githubClient.FetchLatestRelease(ctx, githubRepo)
	if err != nil {
		return nil, err
	}

	latestVersion := forkReleaseVersion(release)
	if latestVersion == "" {
		return nil, fmt.Errorf("invalid release from %s", githubRepo)
	}
	assets := release.assets()
	if s.buildType == "release" && compareVersions(s.currentVersion, latestVersion) < 0 {
		if _, _, err := platformAssets(latestVersion, assets); err != nil {
			return nil, err
		}
	}

	return &UpdateInfo{
		CurrentVersion: s.currentVersion,
		LatestVersion:  latestVersion,
		HasUpdate:      compareVersions(s.currentVersion, latestVersion) < 0,
		ReleaseInfo: &ReleaseInfo{
			Name:        release.Name,
			Body:        release.Body,
			PublishedAt: release.PublishedAt,
			HTMLURL:     release.HTMLURL,
			Assets:      assets,
		},
		Cached:    false,
		BuildType: s.buildType,
	}, nil
}

func (s *UpdateService) verifyChecksum(ctx context.Context, filePath, checksumURL string) error {
	// Download checksums file
	checksumData, err := s.githubClient.FetchChecksumFile(ctx, checksumURL)
	if err != nil {
		return fmt.Errorf("failed to download checksums: %w", err)
	}

	// Calculate file hash
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	actualHash := hex.EncodeToString(h.Sum(nil))

	// Find expected hash in checksums file
	fileName := filepath.Base(filePath)
	scanner := bufio.NewScanner(strings.NewReader(string(checksumData)))
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Fields(line)
		if len(parts) == 2 && parts[1] == fileName {
			if parts[0] == actualHash {
				return nil
			}
			return fmt.Errorf("checksum mismatch: expected %s, got %s", parts[0], actualHash)
		}
	}

	return fmt.Errorf("checksum not found for %s", fileName)
}

func (s *UpdateService) extractBinary(archivePath, destPath string) error {
	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		return extractBinaryFromZip(archivePath, destPath)
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var reader io.Reader = f

	// Handle gzip compression
	if strings.HasSuffix(archivePath, ".gz") || strings.HasSuffix(archivePath, ".tar.gz") || strings.HasSuffix(archivePath, ".tgz") {
		gzr, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer func() { _ = gzr.Close() }()
		reader = gzr
	}

	// Handle tar archive
	if strings.Contains(archivePath, ".tar") {
		tr := tar.NewReader(reader)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}

			// SECURITY: Prevent Zip Slip / Path Traversal attack
			// Only allow files with safe base names, no directory traversal
			baseName := filepath.Base(hdr.Name)

			// Check for path traversal attempts
			if strings.Contains(hdr.Name, "..") {
				return fmt.Errorf("path traversal attempt detected: %s", hdr.Name)
			}

			// Validate the entry is a regular file
			if hdr.Typeflag != tar.TypeReg {
				continue // Skip directories and special files
			}

			// Only extract the specific binary we need
			if baseName == "sub2api" || baseName == "sub2api.exe" {
				// Additional security: limit file size (max 500MB)
				const maxBinarySize = 500 * 1024 * 1024
				if hdr.Size > maxBinarySize {
					return fmt.Errorf("binary too large: %d bytes (max %d)", hdr.Size, maxBinarySize)
				}

				out, err := os.Create(destPath)
				if err != nil {
					return err
				}

				// Use LimitReader to prevent decompression bombs
				limited := io.LimitReader(tr, maxBinarySize)
				if _, err := io.Copy(out, limited); err != nil {
					_ = out.Close()
					return err
				}
				if err := out.Close(); err != nil {
					return err
				}
				return nil
			}
		}
		return fmt.Errorf("binary not found in archive")
	}

	// Direct copy for non-tar files (with size limit)
	const maxBinarySize = 500 * 1024 * 1024
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}

	limited := io.LimitReader(reader, maxBinarySize)
	if _, err := io.Copy(out, limited); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func extractBinaryFromZip(archivePath, destPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	const maxBinarySize = 500 * 1024 * 1024
	for _, entry := range zr.File {
		cleanName := filepath.ToSlash(entry.Name)
		if strings.Contains(cleanName, "..") {
			return fmt.Errorf("path traversal attempt detected: %s", entry.Name)
		}
		if entry.FileInfo().IsDir() || !entry.Mode().IsRegular() {
			continue
		}
		baseName := filepath.Base(cleanName)
		if baseName != "sub2api" && baseName != "sub2api.exe" {
			continue
		}
		if entry.UncompressedSize64 > uint64(maxBinarySize) {
			return fmt.Errorf("binary too large: %d bytes (max %d)", entry.UncompressedSize64, maxBinarySize)
		}

		rc, err := entry.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(destPath)
		if err != nil {
			_ = rc.Close()
			return err
		}
		limited := io.LimitReader(rc, maxBinarySize+1)
		written, copyErr := io.Copy(out, limited)
		_ = rc.Close()
		if copyErr != nil {
			_ = out.Close()
			return copyErr
		}
		if written > maxBinarySize {
			_ = out.Close()
			return fmt.Errorf("binary exceeds maximum allowed size (%d bytes)", maxBinarySize)
		}
		return out.Close()
	}
	return fmt.Errorf("binary not found in zip archive")
}

func (s *UpdateService) getFromCache(ctx context.Context) (*UpdateInfo, error) {
	data, err := s.cache.GetUpdateInfo(ctx)
	if err != nil {
		return nil, err
	}

	var cached struct {
		Latest      string       `json:"latest"`
		ReleaseInfo *ReleaseInfo `json:"release_info"`
		Timestamp   int64        `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(data), &cached); err != nil {
		return nil, err
	}

	if time.Now().Unix()-cached.Timestamp > updateCacheTTL {
		return nil, fmt.Errorf("cache expired")
	}
	if !releaseVersionPattern.MatchString(cached.Latest) || cached.ReleaseInfo == nil ||
		cached.ReleaseInfo.HTMLURL != releasesURL+"/tag/v"+cached.Latest {
		return nil, fmt.Errorf("invalid cached release for %s", githubRepo)
	}
	if s.buildType == "release" && compareVersions(s.currentVersion, cached.Latest) < 0 {
		if _, _, err := platformAssets(cached.Latest, cached.ReleaseInfo.Assets); err != nil {
			return nil, err
		}
	}

	return &UpdateInfo{
		CurrentVersion: s.currentVersion,
		LatestVersion:  cached.Latest,
		HasUpdate:      compareVersions(s.currentVersion, cached.Latest) < 0,
		ReleaseInfo:    cached.ReleaseInfo,
		Cached:         true,
		BuildType:      s.buildType,
	}, nil
}

func (s *UpdateService) saveToCache(ctx context.Context, info *UpdateInfo) {
	cacheData := struct {
		Latest      string       `json:"latest"`
		ReleaseInfo *ReleaseInfo `json:"release_info"`
		Timestamp   int64        `json:"timestamp"`
	}{
		Latest:      info.LatestVersion,
		ReleaseInfo: info.ReleaseInfo,
		Timestamp:   time.Now().Unix(),
	}

	data, _ := json.Marshal(cacheData)
	_ = s.cache.SetUpdateInfo(ctx, string(data), time.Duration(updateCacheTTL)*time.Second)
}

// Compare the upstream base first, then the numeric fork revision (q10 > q9).
func compareVersions(current, latest string) int {
	currentParts := parseVersion(current)
	latestParts := parseVersion(latest)

	for i := range currentParts {
		if currentParts[i] < latestParts[i] {
			return -1
		}
		if currentParts[i] > latestParts[i] {
			return 1
		}
	}
	return 0
}

func parseVersion(v string) [4]int {
	base, revision, _ := strings.Cut(strings.TrimPrefix(v, "v"), "-")
	var result [4]int
	if number, ok := strings.CutPrefix(revision, "q"); ok {
		if n, err := strconv.Atoi(number); err == nil && n > 0 {
			result[3] = n
		}
	}
	parts := strings.Split(base, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		if parsed, err := strconv.Atoi(parts[i]); err == nil {
			result[i] = parsed
		}
	}
	return result
}
