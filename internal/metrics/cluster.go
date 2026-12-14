package metrics

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

type ClusterSource struct {
	Catalog *ent.Client
}

func (source ClusterSource) Snapshot(ctx context.Context) (string, error) {
	movieCount, err := source.Catalog.Movie.Query().Count(ctx)
	if err != nil {
		return "", err
	}
	fileCount, err := source.Catalog.MediaFile.Query().Count(ctx)
	if err != nil {
		return "", err
	}
	lines := []string{
		fmt.Sprintf("bonnyread_movies %d", movieCount),
		fmt.Sprintf("bonnyread_library_files %d", fileCount),
	}
	for _, phase := range []download.Phase{
		download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading,
		download.PhaseDuplicateHeld, download.PhaseImportBlocked, download.PhaseImporting,
		download.PhaseImported, download.PhaseFailed,
	} {
		count, err := source.Catalog.Download.Query().Where(download.PhaseEQ(phase)).Count(ctx)
		if err != nil {
			return "", err
		}
		if count > 0 {
			lines = append(lines, fmt.Sprintf(`bonnyread_downloads{state="%s"} %d`, phase, count))
		}
	}
	issues, err := source.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).All(ctx)
	if err != nil {
		return "", err
	}
	severity := map[string]map[string]int{}
	for _, issue := range issues {
		if severity[issue.CheckID] == nil {
			severity[issue.CheckID] = map[string]int{}
		}
		severity[issue.CheckID][string(issue.Severity)]++
	}
	for checkID, counts := range severity {
		for level, count := range counts {
			lines = append(lines, fmt.Sprintf(`bonnyread_health_issues{check="%s",severity="%s"} %d`, checkID, level, count))
		}
	}
	lines = append(lines, "bonnyread_nodes_live 1")
	return FormatGauges(lines), nil
}