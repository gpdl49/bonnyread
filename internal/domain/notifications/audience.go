package notifications

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Kind interface {
	CanReceive(context.Context, *ent.Client, access.Principal, contract.EventType, contract.Source) (bool, error)
}

type Requests interface {
	Audience(context.Context, *ent.Client, access.Principal, string, string) (bool, error)
}

type Audience struct {
	movie, tv Kind
	requests  Requests
}

func NewAudience(movie, tv Kind, requests Requests) *Audience {
	return &Audience{movie: movie, tv: tv, requests: requests}
}

func (a *Audience) CanReceive(ctx context.Context, catalog *ent.Client, owner string, kind contract.EventType, source contract.Source) (bool, error) {
	u, err := catalog.User.Get(ctx, owner)
	if ent.IsNotFound(err) || (err == nil && u.Disabled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := identity.LoadAssignments(ctx, catalog, owner)
	if err != nil {
		return false, err
	}
	assignments, grants := access.ScopedAssignments(u, rows)
	principal := access.Principal{UserID: owner, Assignments: assignments, Grants: grants}
	if kind.Admin {
		return principal.Can(kind.Permission) && principal.Can("notification:manage"), nil
	}
	if source.Subject.Kind == access.KindTV {
		return a.tv.CanReceive(ctx, catalog, principal, kind, source)
	}
	if source.Subject.Kind == profiles.ProfileDatabaseTarget {
		// Profile permissions are not scoped to libraries or owners.
		return principal.Can(kind.Permission), nil
	}
	if source.Subject.Kind == "request" {
		return a.requests.Audience(ctx, catalog, principal, kind.ID, source.Subject.ID)
	}
	if source.Subject.Kind == "issue" {
		return requestpolicy.IssueAudience(ctx, catalog, principal, source.Subject.ID)
	}
	if source.Subject.Kind != "movie" {
		return false, nil
	}
	return a.movie.CanReceive(ctx, catalog, principal, kind, source)
}
