package panel

import (
	"encoding/json"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/backup"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

func init() {
	registerLiveStream(backupStatusStream)
}

type bkConfigView struct {
	Configured bool       `json:"configured"`
	Server     *bkServer  `json:"server,omitempty"`
	Set        []string   `json:"set"`
	Suggested  bkSchedule `json:"suggested"`
}

type bkReminderView struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func backupObserve(s *server) (observer, *fleet.Observe) {
	ob, ok := s.be.(observer)
	if !ok {
		return nil, nil
	}
	return ob, ob.Observe()
}

func boundBackupJob(j fleet.BackupJob) fleet.BackupJob {
	if len(j.Conflicts) > 0 {
		if raw, err := json.Marshal(j); err == nil && len(raw) > liveMaxValueBytes {
			j.Conflicts = append([]string(nil), j.Conflicts[:min(len(j.Conflicts), 64)]...)
		}
	}
	return j
}

func boundBackupRecentJobs(recent []fleet.BackupJob) []fleet.BackupJob {
	if len(recent) == 0 {
		return nil
	}
	out := make([]fleet.BackupJob, len(recent))
	for i, j := range recent {
		// Keep recent_jobs compact so it never approaches liveMaxValueBytes.
		j.Conflicts = nil
		out[i] = j
	}
	return out
}

func backupStatusStream(s *server) liveStream {
	return liveStream{
		name: "backup.status",
		dirty: func(_, kind, key string) (string, bool) {
			if kind != fleet.EventBackup {
				return "", false
			}
			switch key {
			case "schedule", "reminder":
				return key, true
			default:
				return "*", true
			}
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			ob, o := backupObserve(s)
			if o == nil || o.Backup == nil {
				return nil, fleet.ErrUnavailable
			}
			now := o.Backup.Now()
			full := keys == nil
			want := make(map[string]bool, len(keys))
			for _, k := range keys {
				if k == "*" {
					full = true
					break
				}
				want[k] = true
			}

			out := make(map[string]any)
			if full || want["config"] {
				cfg := bkConfigView{
					Configured: false,
					Set:        backup.SetDirs(),
					Suggested:  scheduleViewAt(backup.SuggestSchedule(), false, now),
				}
				if srv, ok := o.Backup.Server(); ok {
					cfg.Configured = true
					cfg.Server = serverView(srv)
				}
				out["config"] = cfg
			}
			if full || want["schedule"] {
				out["schedule"] = scheduleViewAt(o.Backup.Schedule(), true, now)
			}
			if full || want["last_backup"] {
				if last, ok := o.Backup.LastBackup(); ok {
					out["last_backup"] = last
				}
			}
			if full || want["job"] || want["last_job"] || want["recent_jobs"] {
				cur, lastTerm, recent := ob.BackupJobSnapshot()
				if cur != nil {
					out["job"] = boundBackupJob(*cur)
				}
				if lastTerm != nil {
					out["last_job"] = boundBackupJob(*lastTerm)
				}
				if len(recent) > 0 {
					out["recent_jobs"] = boundBackupRecentJobs(recent)
				}
			}
			if full || want["reminder"] {
				if rem, ok := ob.BackupReminderView(now); ok {
					out["reminder"] = bkReminderView{Kind: rem.Kind, Message: rem.Message}
				}
			}
			return out, nil
		},
	}
}
