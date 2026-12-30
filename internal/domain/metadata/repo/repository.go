package repo

import "github.com/gpdl49/bonnyread/internal/platform/store"

// Repository owns metadata documents, refresh roots and numbering persistence.
type Repository struct {
	db *store.Store
}

func New(db *store.Store) *Repository {
	return &Repository{db: db}
}
