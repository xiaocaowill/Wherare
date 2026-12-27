package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"wherare/internal/protocol"
)

const (
	SettingWindowDays      = "sync_window_days"
	SettingMaxCommits      = "sync_max_commits"
	SettingIntervalMinutes = "sync_interval_minutes"
	SettingOverlapSeconds  = "sync_overlap_seconds"
)

func DefaultSettings() protocol.SyncSettings {
	return protocol.SyncSettings{
		WindowDays:      30,
		MaxCommits:      256,
		IntervalMinutes: 10,
		OverlapSeconds:  300,
	}
}

func (s *Store) GetSettings(ctx context.Context) (protocol.SyncSettings, error) {
	settings := DefaultSettings()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return settings, fmt.Errorf("read settings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return settings, err
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			continue
		}
		switch key {
		case SettingWindowDays:
			settings.WindowDays = n
		case SettingMaxCommits:
			settings.MaxCommits = n
		case SettingIntervalMinutes:
			settings.IntervalMinutes = n
		case SettingOverlapSeconds:
			settings.OverlapSeconds = n
		}
	}
	return settings, rows.Err()
}

func (s *Store) SaveSettings(ctx context.Context, values map[string]string, updatedBy *int64, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for key, value := range values {
		var actor any
		if updatedBy != nil {
			actor = *updatedBy
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value, updated_by, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value,
			    updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			key, value, actor, unix(now)); err != nil {
			return fmt.Errorf("save setting %s: %w", key, err)
		}
	}
	return tx.Commit()
}
