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
	movie         MovieKind
	tv            TVKind
	renameScope   func(context.Context, *ent.Client) (func(RenamePlanEntry) bool, error)
	suppressWatch func(string, string)
	downloadDir   string
}

type MovieKind interface {
	RenameEntries(context.Context, *store.Tx, *RenamePlan, *ent.Title) (string, error)
	PublishFiles(context.Context, *store.Tx, int64) error
	Movies(context.Context, *ent.Client) ([]*catalogrow.Movie, error)
	MoviePreviewInputs(context.Context, *ent.Client, []*catalogrow.Movie) ([]MoviePreviewInput, error)
}

type TVKind interface {
	RenameEntries(context.Context, *store.Tx, *RenamePlan, *ent.Title) error
}

type MoviePreviewInput struct {
	Movie        naming.Movie
	OriginalName string
}

type Hooks struct {
	RenameScope   func(context.Context, *ent.Client) (func(RenamePlanEntry) bool, error)
	SuppressWatch func(string, string)
	DownloadDir   string
}

func New(db *store.Store, rootReadLock, rootWriteLock sync.Locker, hooks Hooks, movie MovieKind, tv TVKind) *Service {
	return &Service{
		store: db, rootReadLock: rootReadLock, rootWriteLock: rootWriteLock,
		movie: movie, tv: tv, renameScope: hooks.RenameScope,
		suppressWatch: hooks.SuppressWatch, downloadDir: hooks.DownloadDir,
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
