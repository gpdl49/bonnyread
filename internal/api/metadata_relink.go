package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
)

type metadataRelinkBackend interface {
	RelinkMetadata(context.Context, metadata.RelinkRequest) (metadata.RelinkImpact, error)
}

func (s *server) RelinkMetadata(ctx context.Context, req gen.RelinkMetadataRequestObject) (gen.RelinkMetadataResponseObject, error) {
	backend, ok := s.backend.(metadataRelinkBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Metadata re-linking is unavailable."}
	}
	request := metadata.RelinkRequest{Kind: string(req.Body.Kind), From: req.Body.From, To: req.Body.To, Preview: deref(req.Body.Preview)}
	if req.Body.Confirmed != nil {
		for _, pair := range *req.Body.Confirmed {
			request.Confirmed = append(request.Confirmed, metadata.EpisodePair{From: pair.From, To: pair.To})
		}
	}
	impact, err := backend.RelinkMetadata(ctx, request)
	switch {
	case errors.Is(err, metadata.ErrInvalidRelink):
		return nil, &Problem{Status: 422, Code: "validation_failed", Detail: err.Error()}
	case errors.Is(err, metadata.ErrRelinkSource):
		return nil, &Problem{Status: 409, Code: "conflict", Detail: "Only a removed title or a blocked provider merge can be re-linked."}
	case errors.Is(err, metadata.ErrRelinkTarget):
		return nil, &Problem{Status: 422, Code: "validation_failed", Detail: "The provider could not confirm the replacement ID."}
	case errors.Is(err, importing.ErrCatalogueFoldBusy):
		return nil, &Problem{Status: 409, Code: "conflict", Detail: "An import or library operation is still running. Try again after it finishes."}
	case errors.Is(err, metadata.ErrRelinkPreview), errors.Is(err, metadatarepo.ErrIdentityChanged):
		return nil, &Problem{Status: 409, Code: "conflict", Detail: "The mapping changed. Preview the re-link again."}
	case err != nil:
		return nil, err
	}
	out := gen.RelinkMetadata200JSONResponse{From: impact.From, To: impact.To, FromTitle: impact.FromTitle, ToTitle: impact.ToTitle,
		Fold: impact.Fold, Blocked: impact.Blocked, Applied: impact.Applied, Preview: impact.Preview,
		Episodes: make([]gen.MetadataRelinkEpisode, 0, len(impact.Episodes))}
	for _, ep := range impact.Episodes {
		out.Episodes = append(out.Episodes, gen.MetadataRelinkEpisode{From: ep.From, To: ep.To, Season: ep.Season, Number: ep.Number,
			Title: ep.Title, Verdict: ep.Verdict})
	}
	return out, nil
}
