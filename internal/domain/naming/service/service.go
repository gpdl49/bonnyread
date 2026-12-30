package service

import (
	"context"
	"sync"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Service struct {
	store         *store.Store
	rootReadLock  sync.Locker
	rootWriteLock sync.Locker
	movieEntries  func(context.Context, *store.Tx, *RenamePlan) (string, error)
	tvEntries     func(context.Context, *store.Tx, *RenamePlan) error
	renameScope   func(context.Context, *ent.Client) (func(RenamePlanEntry) bool, error)
	suppressWatch func(string, string)
	publishFiles  func(context.Context, *store.Tx, int64) error
	moviePreviews MoviePreviews
}

type MoviePreviews struct {
	Movies func(context.Context, *ent.Client) ([]*catalogrow.Movie, error)
	Inputs func(context.Context, *ent.Client, []*catalogrow.Movie) ([]MoviePreviewInput, error)
}

type MoviePreviewInput struct {
	Movie        naming.Movie
	OriginalName string
}

type Hooks struct {
	MovieEntries  func(context.Context, *store.Tx, *RenamePlan) (string, error)
	TVEntries     func(context.Context, *store.Tx, *RenamePlan) error
	RenameScope   func(context.Context, *ent.Client) (func(RenamePlanEntry) bool, error)
	SuppressWatch func(string, string)
	PublishFiles  func(context.Context, *store.Tx, int64) error
	MoviePreviews MoviePreviews
}

func New(db *store.Store, rootReadLock, rootWriteLock sync.Locker, hooks Hooks) *Service {
	return &Service{
		store: db, rootReadLock: rootReadLock, rootWriteLock: rootWriteLock,
		movieEntries: hooks.MovieEntries, tvEntries: hooks.TVEntries, renameScope: hooks.RenameScope,
		suppressWatch: hooks.SuppressWatch, publishFiles: hooks.PublishFiles, moviePreviews: hooks.MoviePreviews,
	}
}

type Problem struct {
	Status int
	Code   string
	Detail string
	Issues []NamingIssue
	Fields []NamingFieldOutcome
}

func (err *Problem) Error() string { return err.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func value[T any](pointer *T) T {
	if pointer != nil {
		return *pointer
	}
	var zero T
	return zero
}
