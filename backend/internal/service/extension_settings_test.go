//go:build unit

package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type extensionFailureRepo struct {
	SettingRepository
}

func (extensionFailureRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, context.DeadlineExceeded
}

func TestExtensionFlagsFailureRecovery(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	ctx := context.Background()
	svc := NewSettingService(extensionFailureRepo{}, &config.Config{})
	require.ErrorIs(t, svc.loadExtensionFlags(ctx), context.DeadlineExceeded)
	require.False(t, extensionEnabled(extLiveUsage))
	require.False(t, UsageInspectionEnabled())
	initial := runtimeExtensions.Load()
	repo := &cyberAllowlistSettingsRepo{authSourceDefaultsRepoStub{values: map[string]string{extLiveUsage: "false"}}}
	svc = NewSettingService(repo, &config.Config{})
	flags, err := svc.GetExtensionFlags(ctx)
	require.NoError(t, err)
	require.True(t, UsageInspectionEnabled())
	flags[extLiveUsage] = true
	require.False(t, extensionEnabled(extLiveUsage))
	refreshExtensionSnapshot(initial, flags)
	require.False(t, extensionEnabled(extLiveUsage))
}

func TestExtensionFlagsPersistenceAndFallback(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	ctx := context.Background()
	repo := &cyberAllowlistSettingsRepo{authSourceDefaultsRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, &config.Config{})
	browser := &BrowserIdentityService{settings: repo}
	flags, err := svc.GetExtensionFlags(ctx)
	require.NoError(t, err)
	for _, key := range extensionKeys {
		optIn := key == extBrowserAuto || key == extStreamBodyZstd || key == extStreamBodyDisk || key == extExportDisk ||
			key == extSegmentedJSON || key == extSegmentedZstd || key == extToolMemory ||
			key == extSmartResources || key == extRustCore
		require.Equal(t, !optIn, flags[key], key)
	}
	on, err := browser.Enabled(ctx)
	require.NoError(t, err)
	require.True(t, on)
	require.NoError(t, svc.UpdateSettings(ctx, &SystemSettings{ExtensionFlags: ExtensionFlags{extBrowserIdentity: false, extLiveUsage: false}}))
	require.NoError(t, svc.UpdateSettings(ctx, &SystemSettings{ExtensionFlags: ExtensionFlags{extClaudeGzip: false}}))
	on, err = browser.Enabled(ctx)
	require.NoError(t, err)
	require.False(t, on)
	require.False(t, extensionEnabled(extLiveUsage))
	require.False(t, extensionEnabled(extClaudeGzip))
	require.True(t, extensionEnabled(extCodexZstd))
	_, err = browser.Reset(ctx, 1)
	require.Error(t, err)
	_, n, err := ListUsageInflightPage(ctx, 0, 1)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Error(t, svc.UpdateSettings(ctx, &SystemSettings{ExtensionFlags: ExtensionFlags{extClaudeGzip: true, "unknown": true}}))
	require.False(t, extensionEnabled(extClaudeGzip))
	require.Equal(t, "false", repo.values[extClaudeGzip])
	require.NotContains(t, repo.values, "unknown")
}

func TestExtensionFlagsIsolateAccountControls(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	account := wireProfileTestAccount(true)
	c := newConvTestContext(t, []byte(`{}`))
	raw := codexCompressionTestBody()
	want, wire, enc, err := finalizeCodexWireBody(t.Context(), c, account, codexTestResponsesURL, raw)
	require.NoError(t, err)
	require.Equal(t, "zstd", enc)
	require.Equal(t, want, decodeZstd(t, wire))
	account.Extra["codex_request_compression"] = false
	got, plain, enc, err := finalizeCodexWireBody(t.Context(), c, account, codexTestResponsesURL, raw)
	require.NoError(t, err)
	require.Empty(t, enc)
	require.Equal(t, want, got)
	require.Equal(t, want, plain)
	account.Extra["codex_request_compression"] = true
	publishExtensionUpdates(map[string]string{extCodexZstd: "false"})
	require.True(t, codexResponsesWireProfileEnabled(c, account, codexTestResponsesURL))
	require.False(t, codexRequestBodyCompressionEnabled(c, account, codexTestResponsesURL))
	request := newCodexUpstreamTestRequest(t, chatgptCodexURL, raw)
	require.NoError(t, applyCodexRequestCompression(request, account))
	require.Empty(t, request.Header.Get("Content-Encoding"))
	publishExtensionUpdates(map[string]string{extCodexZstd: "true", extCodexStrategy: "false"})
	require.Equal(t, codexFingerprintOff, account.GetCodexFingerprintMode())
	require.False(t, codexFingerprintConvergenceEnabled(account))
	require.NoError(t, applyCodexRequestCompression(request, account))
	require.Equal(t, raw, decodeZstd(t, readRequestBody(t, request.Body)))
	publishExtensionUpdates(map[string]string{extCodexStrategy: "true"})
	require.True(t, codexDeviceWireProfileEnabled(c, account))
}

func TestExtensionFlagsClaudeGzipReuse(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	body := claudeCompressionTestBody(claudeRequestGzipThreshold + 1)
	req, err := http.NewRequest(http.MethodPost, claudeAPIURL, bytes.NewReader(body))
	require.NoError(t, err)
	acct := &Account{Platform: PlatformAnthropic, Extra: map[string]any{claudeRequestGzipExtraKey: true}}
	publishExtensionUpdates(map[string]string{extClaudeGzip: "false"})
	require.NoError(t, applyClaudeRequestCompression(nil, acct, req, body))
	require.Empty(t, req.Header.Get("Content-Encoding"))
	publishExtensionUpdates(map[string]string{extClaudeGzip: "true"})
	require.NoError(t, applyClaudeRequestCompression(nil, acct, req, body))
	first := readRequestBody(t, req.Body)
	_, err = gzipClaudeRequestBody(context.Background(), body, 2)
	require.ErrorIs(t, err, errClaudeCompressedBodyLimit)
	_, err = gzipClaudeRequestBody(context.Background(), []byte("unrelated"), 100)
	require.NoError(t, err)
	replay, err := req.GetBody()
	require.NoError(t, err)
	require.Equal(t, first, readRequestBody(t, replay))
	reader, err := gzip.NewReader(bytes.NewReader(first))
	require.NoError(t, err)
	out, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.Equal(t, body, out)
}
