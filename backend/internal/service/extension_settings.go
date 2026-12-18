package service

import (
	"context"
	"maps"
	"strconv"
	"sync/atomic"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	extBrowserIdentity = "browser_identity_enabled"
	extBrowserAuto     = "browser_identity_cross_channel_default"
	extCodexStrategy   = "codex_strategy_enabled"
	extAntigravity     = "antigravity_identity_enabled"
	extCodexZstd       = "codex_zstd_enabled"
	extClaudeGzip      = "claude_gzip_enabled"
	extLiveUsage       = "usage_inflight_enabled"
	extInspection      = "usage_inspection_enabled"
	extStreamBodyZstd  = "stream_body_zstd_enabled"
	extStreamBodyDisk  = "stream_body_disk_enabled"
	extExportDisk      = "usage_export_disk_enabled"
	extSegmentedJSON   = "responses_segmented_json_enabled"
	extSegmentedZstd   = "responses_segmented_zstd_enabled"
	extToolMemory      = "responses_tool_memory_enabled"
	extSmartResources  = "smart_resources_enabled"
	extRustCore        = "rust_core_enabled"
)

var extensionKeys = []string{
	extBrowserIdentity, extBrowserAuto, extCodexStrategy, extAntigravity, extCodexZstd,
	extClaudeGzip, extLiveUsage, extInspection,
	extStreamBodyZstd, extStreamBodyDisk, extExportDisk, extSegmentedJSON, extSegmentedZstd, extToolMemory,
	extSmartResources, extRustCore,
}

type ExtensionFlags map[string]bool

func extensionDefault(key string) bool {
	switch key {
	case extBrowserAuto, extStreamBodyZstd, extStreamBodyDisk, extExportDisk, extSegmentedJSON, extSegmentedZstd, extToolMemory,
		extSmartResources, extRustCore:
		return false
	default:
		return true
	}
}

func parseExtensionFlags(values map[string]string) ExtensionFlags {
	flags := make(ExtensionFlags, len(extensionKeys))
	for _, key := range extensionKeys {
		value, exists := values[key]
		flags[key] = value == "true" || (!exists && extensionDefault(key))
	}
	return flags
}

func (s *SettingService) GetExtensionFlags(ctx context.Context) (ExtensionFlags, error) {
	prior := runtimeExtensions.Load()
	values, err := s.settingRepo.GetMultiple(ctx, extensionKeys)
	if err != nil {
		return nil, err
	}
	flags := parseExtensionFlags(values)
	refreshExtensionSnapshot(prior, flags)
	return flags, nil
}

// Account and inflight hooks are shared across transports. Publish an immutable
// snapshot after persistence so those hooks never query the DB on a request.
var runtimeExtensions atomic.Pointer[ExtensionFlags]

// On startup a failed read is not evidence that no opt-outs exist. An admin
// read can refresh the snapshot without overwriting a newer concurrent write.
func (s *SettingService) loadExtensionFlags(ctx context.Context) error {
	disabled := make(ExtensionFlags, len(extensionKeys))
	for _, key := range extensionKeys {
		disabled[key] = false
	}
	runtimeExtensions.CompareAndSwap(nil, &disabled)
	_, err := s.GetExtensionFlags(ctx)
	return err
}

func refreshExtensionSnapshot(prior *ExtensionFlags, flags ExtensionFlags) {
	if prior == nil || maps.Equal(*prior, flags) {
		return
	}
	next := maps.Clone(flags)
	runtimeExtensions.CompareAndSwap(prior, &next)
}

func extensionEnabled(key string) bool {
	flags := runtimeExtensions.Load()
	if flags == nil {
		return extensionDefault(key)
	}
	value, ok := (*flags)[key]
	return value || (!ok && extensionDefault(key))
}

func publishExtensionUpdates(updates map[string]string) {
	for {
		prior := runtimeExtensions.Load()
		var next ExtensionFlags
		for _, key := range extensionKeys {
			if raw, ok := updates[key]; ok {
				if next == nil {
					if prior != nil {
						next = maps.Clone(*prior)
					} else {
						next = make(ExtensionFlags)
					}
				}
				next[key] = raw == "true"
			}
		}
		if next == nil || runtimeExtensions.CompareAndSwap(prior, &next) {
			return
		}
	}
}

func (flags ExtensionFlags) writeUpdates(updates map[string]string) error {
	remaining := len(flags)
	for _, key := range extensionKeys {
		if enabled, ok := flags[key]; ok {
			updates[key] = strconv.FormatBool(enabled)
			remaining--
		}
	}
	if remaining != 0 {
		return infraerrors.BadRequest("INVALID_EXTENSION", "Unknown extension switch")
	}
	return nil
}

func UsageInspectionEnabled() bool { return extensionEnabled(extInspection) }

func UsageInflightEnabled() bool { return extensionEnabled(extLiveUsage) }
