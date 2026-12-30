package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"net/http"
	"strconv"
)

func ParseCatalogID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return 0, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TV catalog ID.")
	}
	return id, nil
}

func SeasonSearchIDs(args workflow.Args) (placement, season int64, err error) {
	placement, err = ParseCatalogID(args.TVSeasonPlacement)
	if err != nil {
		return 0, 0, SeasonSearchNotFound()
	}
	season, err = ParseCatalogID(args.Target)
	if err != nil {
		return 0, 0, SeasonSearchNotFound()
	}
	return placement, season, nil
}

func SeasonSearchNotFound() error {
	return problem(http.StatusNotFound, "not_found", "TV season search not found.")
}
