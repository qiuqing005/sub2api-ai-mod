package service

import (
	"encoding/json"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const drainSettingsKey = "non_stream_drain_settings"

// Zero seconds disables draining. A zero concurrency limit preserves the
// original uncapped behavior; normal user and account slots still apply.
type NonStreamDrainSettings struct {
	TimeoutSeconds int `json:"timeout_seconds"`
	MaxConcurrent  int `json:"max_concurrent"`
}

func (p NonStreamDrainSettings) validate() error {
	if p.TimeoutSeconds != 0 && (p.TimeoutSeconds < 30 || p.TimeoutSeconds > 3600) {
		return infraerrors.BadRequest("INVALID_DRAIN_SETTINGS", "Timeout must be 0 or 30-3600 seconds")
	}
	if p.MaxConcurrent < 0 || p.MaxConcurrent > 100000 {
		return infraerrors.BadRequest("INVALID_DRAIN_SETTINGS", "Background concurrency must be between 0 and 100000")
	}
	return nil
}

// Both zero values have operational meanings. Do not turn missing fields
// into an instruction to disable draining or remove a configured cap.
func (p *NonStreamDrainSettings) UnmarshalJSON(data []byte) error {
	var v struct {
		TimeoutSeconds *int `json:"timeout_seconds"`
		MaxConcurrent  *int `json:"max_concurrent"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v.TimeoutSeconds == nil || v.MaxConcurrent == nil {
		return infraerrors.BadRequest("INVALID_DRAIN_SETTINGS", "Both timeout_seconds and max_concurrent are required")
	}
	next := NonStreamDrainSettings{TimeoutSeconds: *v.TimeoutSeconds, MaxConcurrent: *v.MaxConcurrent}
	if err := next.validate(); err != nil {
		return err
	}
	*p = next
	return nil
}

func (p *NonStreamDrainSettings) writeUpdates(updates map[string]string) error {
	if p == nil {
		return nil
	}
	if err := p.validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	updates[drainSettingsKey] = string(raw)
	return nil
}

func (s *SettingService) parseDrainSettings(raw string) *NonStreamDrainSettings {
	var policy NonStreamDrainSettings
	if raw != "" && json.Unmarshal([]byte(raw), &policy) == nil {
		return &policy
	}
	if s != nil && s.cfg != nil {
		return &NonStreamDrainSettings{TimeoutSeconds: s.cfg.Gateway.NonStreamClientDisconnectTimeout}
	}
	return &NonStreamDrainSettings{}
}

// CurrentNonStreamDrainSettings returns a request-local copy without DB I/O.
func (s *SettingService) CurrentNonStreamDrainSettings(fallback int) NonStreamDrainSettings {
	if s != nil {
		if policy := s.drainSettings.Load(); policy != nil {
			return *policy
		}
		if s.cfg != nil {
			fallback = s.cfg.Gateway.NonStreamClientDisconnectTimeout
		}
	}
	return NonStreamDrainSettings{TimeoutSeconds: fallback}
}
