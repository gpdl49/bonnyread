package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/platform/health"
)

// backupAgeCheck keeps the existing health check schedule and issue contract.
type backupAgeCheck struct{ health.BackupCheck }

func (check backupAgeCheck) Run(ctx context.Context) ([]health.Issue, error) {
	latest, err := backup.NewestPhysical(check.Dir)
	if err != nil {
		return check.BackupCheck.Run(ctx)
	}
	now := time.Now()
	if check.Now != nil {
		now = check.Now()
	}
	age := now.Sub(latest)
	if !latest.IsZero() && age <= check.MaxAge {
		return nil, nil
	}
	args := map[string]any{"directory": check.Dir, "maxAgeSeconds": int64(check.MaxAge.Seconds()), "found": !latest.IsZero()}
	if !latest.IsZero() {
		args["ageSeconds"] = int64(age.Seconds())
	}
	return []health.Issue{{Code: health.CodeBackupStale, Severity: health.SeverityWarning, Subject: "backup", Args: args}}, nil
}
