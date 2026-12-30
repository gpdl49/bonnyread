package app

import (
	"context"
	"net/url"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) setupNotifications(config Config) {
	publicURL := config.PublicOrigin
	if publicURL == "" {
		publicURL = "http://127.0.0.1:7979"
	}
	if config.MountPath != "" {
		if origin, err := url.Parse(publicURL); err == nil {
			publicURL = origin.JoinPath(config.MountPath).String()
		}
	}
	node := config.NodeID
	if node == "" {
		node = app.server.InstanceID
	}
	app.notifications = notify.New(app.store, notify.Options{
		Instance: contract.Instance{Name: "Bonnyread", URL: publicURL},
		NodeID:   node, AllowScripts: !config.DisableScripts,
		Scrub: metrics.Secrets.String, CanReceive: app.notificationAudience, OutboundClient: notify.NewOutboundClient,
		OnDiscard: map[string]func(context.Context, *store.Tx, *rivertype.JobRow) error{requestpolicy.FulfilArgs{}.Kind(): app.requests.NotifyDiscardedFulfilment},
	})
}

func (app *App) notificationAudience(ctx context.Context, catalog *ent.Client, owner string, kind contract.EventType, source contract.Source) (bool, error) {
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
		return tv.NotificationAudience(ctx, catalog, principal, kind, source)
	}
	if source.Subject.Kind == profiles.ProfileDatabaseTarget {
		// Profile permissions are not scoped to libraries or owners.
		return principal.Can(kind.Permission), nil
	}
	if source.Subject.Kind == "request" {
		return app.requests.Audience(ctx, catalog, principal, kind.ID, source.Subject.ID)
	}
	if source.Subject.Kind == "issue" {
		return requestpolicy.IssueAudience(ctx, catalog, principal, source.Subject.ID)
	}
	if source.Subject.Kind != "movie" {
		return false, nil
	}
	id, err := strconv.ParseInt(source.Subject.ID, 10, 64)
	if err != nil {
		return false, err
	}
	movie, err := catalogrow.MovieByID(ctx, catalog, id)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := moviecatalog.Target(ctx, catalog, movie)
	if err != nil {
		return false, err
	}
	target.OwnerID = source.OwnerID
	return access.Authorize(principal, kind.Permission, &target) == nil, nil
}
