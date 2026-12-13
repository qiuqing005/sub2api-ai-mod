package service

import (
	"context"
	"log/slog"
	"time"
)

// One worker per process, not one timer per event. Each indexed batch is small;
// SKIP LOCKED lets overlapping deployment instances share work without waiting.
func (s *ContentModerationService) cyberRawCleanupWorker() {
	timer := time.NewTimer(5 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.cyberWorkCtx.Done():
			return
		case <-timer.C:
			if err := s.cleanupCyberRawOnce(s.cyberWorkCtx, time.Now()); err != nil {
				slog.Warn("content_moderation.cyber_raw_cleanup_failed", "error", err)
			}
			timer.Reset(5 * time.Minute)
		}
	}
}

func (s *ContentModerationService) cleanupCyberRawOnce(parent context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	cfg, err := s.loadConfig(ctx)
	if err != nil || cfg.CyberRawRetentionDays == 0 {
		return err
	}
	before := now.Add(-time.Duration(cfg.CyberRawRetentionDays) * 24 * time.Hour)
	for batch := 0; batch < 4; batch++ {
		count, err := s.repo.CleanupExpiredCyberRawInput(ctx, before)
		if err != nil {
			return err
		}
		if count < 128 {
			break
		}
	}
	return nil
}
