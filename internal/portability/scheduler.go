package portability

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Automatic backups (ronda B): the original's startBackupScheduler
// (services/backups.ts) ported in-process. A 60s tick reads the
// schedule from settings.backup_schedule (the original's key, so a
// schedule written by either binary is honored by both), fires at
// or after the local wall-clock HH:MM once per intervalDays, and
// stamps settings.backup_last_run_day before writing so a failed
// dump does not retry every minute. The dump is the existing
// format-1 CreateBackup with source 'scheduled' (auto-backup-*
// filename), which also prunes the auto-dump pile.
//
// Retention: the original bounds scheduled+pre-update dumps to
// AUTO_BACKUP_DUMP_RETENTION (default 10, 0 = keep all) and never
// touches manual/pre-restore dumps. gollm-api keeps that env and
// adds settings.gollm_backup_retention so the owner can set it
// from Datos without an env edit; the gollm_* key keeps Level B
// equality (the original ignores unknown settings). Env wins when
// set, like the original.

const (
	settingBackupSchedule   = "backup_schedule"
	settingBackupLastRunDay = "backup_last_run_day"
	settingBackupRetention  = "gollm_backup_retention"
	defaultAutoRetention    = 10
)

// AutoDumpRetention resolves the retention cap: env
// AUTO_BACKUP_DUMP_RETENTION (original) > settings
// gollm_backup_retention > 10. Invalid values fall back to 10,
// like the original's getAutoDumpRetention.
func AutoDumpRetention(ctx context.Context, q Querier) int {
	if raw := strings.TrimSpace(os.Getenv("AUTO_BACKUP_DUMP_RETENTION")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
		return defaultAutoRetention
	}
	if raw, ok := getSetting(ctx, q, settingBackupRetention); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 0 {
			return n
		}
	}
	return defaultAutoRetention
}

// SetBackupRetention stores the Datos retention choice.
func SetBackupRetention(ctx context.Context, q Querier, keep int) error {
	if keep < 0 {
		return httpErr(400, "retention must be 0 or more (0 keeps every automatic backup)")
	}
	return setSetting(ctx, q, settingBackupRetention, strconv.Itoa(keep))
}

// PruneAutoDumps mirrors pruneAutoDumps: keep the newest `keep`
// scheduled/pre-update dumps, delete the rest (file + index row).
// Manual and pre-restore dumps are never touched. keep<=0 is the
// documented opt-out. A row whose file lies outside the database
// directory is left alone, like the original.
func PruneAutoDumps(ctx context.Context, q Querier, dbPath string, keep int) int {
	if keep <= 0 {
		return 0
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id FROM backups
		WHERE source IN ('scheduled', 'pre-update')
		  AND id NOT IN (
			SELECT id FROM backups
			WHERE source IN ('scheduled', 'pre-update')
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		  )
		ORDER BY id ASC`, keep)
	if err != nil {
		return 0
	}
	var stale []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			stale = append(stale, id)
		}
	}
	rows.Close()
	deleted := 0
	for _, id := range stale {
		if err := DeleteBackup(ctx, q, dbPath, id); err == nil {
			deleted++
		}
	}
	return deleted
}

func localDayKey(now time.Time) string {
	return now.Format("2006-01-02")
}

// backupDue is the scheduler tick decision, split out for tests.
// now is local time; lastRunDay is settings.backup_last_run_day.
func backupDue(schedule BackupSchedule, lastRunDay string, now time.Time) bool {
	if !schedule.Enabled {
		return false
	}
	hhmm := now.Format("15:04")
	if hhmm < schedule.Time {
		return false
	}
	today := localDayKey(now)
	if lastRunDay == today {
		return false
	}
	interval := schedule.IntervalDays
	if interval < 1 {
		interval = 1
	}
	if lastRunDay != "" {
		last, err := time.ParseInLocation("2006-01-02", lastRunDay, now.Location())
		if err == nil {
			todayDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			daysSince := int(todayDate.Sub(last).Hours() / 24)
			if daysSince < interval {
				return false
			}
		}
	}
	return true
}

// NextBackupRun computes the next scheduled fire time (local), or
// zero when disabled. It mirrors backupDue: the first day at/after
// lastRunDay+intervalDays whose HH:MM is still ahead (today counts
// when the time has not passed and today is not already run).
func NextBackupRun(schedule BackupSchedule, lastRunDay string, now time.Time) time.Time {
	if !schedule.Enabled {
		return time.Time{}
	}
	var hh, mm int
	if _, err := fmt.Sscanf(schedule.Time, "%d:%d", &hh, &mm); err != nil {
		hh, mm = 3, 0
	}
	interval := schedule.IntervalDays
	if interval < 1 {
		interval = 1
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
	if lastRunDay != "" {
		if last, err := time.ParseInLocation("2006-01-02", lastRunDay, now.Location()); err == nil {
			earliest := time.Date(last.Year(), last.Month(), last.Day(), hh, mm, 0, 0, now.Location()).
				AddDate(0, 0, interval)
			if earliest.After(day) {
				day = earliest
			}
		}
	}
	if !day.After(now) {
		// Today's slot already passed (or already ran): the next
		// eligible day is intervalDays after the last run, or
		// tomorrow when nothing has run yet and the slot passed.
		if lastRunDay == localDayKey(now) {
			day = day.AddDate(0, 0, interval)
		} else if day.Before(now) {
			// Due right now (tick will fire within a minute);
			// report now's slot as the next run.
			return day
		}
	}
	return day
}

// BackupScheduleState is what Datos shows: the schedule, the
// retention cap, and last/next run.
type BackupScheduleState struct {
	BackupSchedule
	Retention  int         `json:"retention"`
	LastRunDay string      `json:"lastRunDay"`
	NextRun    string      `json:"nextRun"`
	LastBackup *BackupMeta `json:"lastBackup"`
}

// ReadBackupScheduleState assembles the Datos view.
func ReadBackupScheduleState(ctx context.Context, q Querier, now time.Time) BackupScheduleState {
	schedule := ReadBackupSchedule(ctx, q)
	lastRunDay, _ := getSetting(ctx, q, settingBackupLastRunDay)
	state := BackupScheduleState{
		BackupSchedule: schedule,
		Retention:      AutoDumpRetention(ctx, q),
		LastRunDay:     lastRunDay,
	}
	if next := NextBackupRun(schedule, lastRunDay, now); !next.IsZero() {
		state.NextRun = next.Format(time.RFC3339)
	}
	var id int64
	if err := q.QueryRowContext(ctx,
		`SELECT id FROM backups WHERE source = 'scheduled' ORDER BY id DESC LIMIT 1`).Scan(&id); err == nil {
		if row, err := readBackupRecord(ctx, q, id); err == nil {
			meta := row.meta
			state.LastBackup = &meta
		}
	}
	return state
}

// RunBackupTick is one scheduler tick against a real pool. It
// returns the created backup, or nil when not due. Exported for
// tests and for the boot tick.
func RunBackupTick(ctx context.Context, pool *sql.DB, dbPath string, now time.Time) (*BackupMeta, error) {
	schedule := ReadBackupSchedule(ctx, pool)
	lastRunDay, _ := getSetting(ctx, pool, settingBackupLastRunDay)
	if !backupDue(schedule, lastRunDay, now) {
		return nil, nil
	}
	// Stamp before writing, like the original: a failed dump does
	// not retry every minute for the rest of the day.
	if err := setSetting(ctx, pool, settingBackupLastRunDay, localDayKey(now)); err != nil {
		return nil, err
	}
	meta, err := CreateBackup(ctx, pool, dbPath, nil, "scheduled")
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

var schedulerOnce sync.Once

// StartBackupScheduler launches the in-process scheduler goroutine
// (60s tick + immediate tick, like the original). It opens its own
// pool on dbPath so it never shares the request connection, and
// runs at most once per process. Callers gate it to `serve`.
func StartBackupScheduler(dbPath string, open func(string) (*sql.DB, error)) {
	schedulerOnce.Do(func() {
		go func() {
			pool, err := open(dbPath)
			if err != nil {
				slog.Warn("backup scheduler not started", "db", dbPath, "error", err)
				return
			}
			defer pool.Close()
			tick := func() {
				meta, err := RunBackupTick(context.Background(), pool, dbPath, time.Now())
				if err != nil {
					slog.Warn("scheduled backup failed", "error", err)
					return
				}
				if meta != nil {
					slog.Info("scheduled backup created", "file", meta.Filename, "bytes", meta.Filesize)
				}
			}
			tick()
			ticker := time.NewTicker(60 * time.Second)
			defer ticker.Stop()
			for range ticker.C {
				tick()
			}
		}()
	})
}
