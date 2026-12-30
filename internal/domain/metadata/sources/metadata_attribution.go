package sources

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
)

type SourceStatus struct {
	Source      projectkeys.Source
	Attribution metadata.Attribution
	Credentials credentials.Status
}

// ListSources lists configured providers in display order (MET-093, MET-096).
// TheXEM is not wired yet.
func (sources *Sources) ListSources(ctx context.Context, resolver *credentials.Resolver) ([]SourceStatus, error) {
	result := make([]SourceStatus, 0, len(projectkeys.Sources))
	for _, key := range projectkeys.Sources {
		var client metadata.Source
		switch key {
		case projectkeys.TVDB:
			if c := sources.TVDB(); c != nil {
				client = c
			}
		case projectkeys.TMDb:
			if c := sources.TMDb(); c != nil {
				client = c
			}
		}
		if client == nil {
			continue
		}
		status, err := resolver.Status(ctx, key)
		if err != nil {
			return nil, err
		}
		result = append(result, SourceStatus{Source: key, Attribution: client.Info().Attribution, Credentials: status})
	}
	return result, nil
}
