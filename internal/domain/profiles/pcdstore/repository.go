package pcdstore

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type FormatFacts func(domain, title string) (cond.Facts, error)

// Repository owns PCD persistence and materialisation. Transaction methods
// use the caller's transaction for both catalog writes and publication.
type Repository struct {
	db          *store.Store
	formatFacts FormatFacts
}

func New(db *store.Store, formatFacts FormatFacts) *Repository {
	return &Repository{db: db, formatFacts: formatFacts}
}

// ParseFormatFacts uses the parser selected for materialised format tests.
func (repo *Repository) ParseFormatFacts(domain, title string) (cond.Facts, error) {
	if repo.formatFacts == nil {
		return cond.Facts{}, errors.New("PCD materialisation has no parser projection")
	}
	return repo.formatFacts(domain, title)
}
