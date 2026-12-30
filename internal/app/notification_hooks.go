package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/notifications"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"net/url"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/riverqueue/river/rivertype"

	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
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
		Scrub: metrics.Secrets.String, CanReceive: app.notificationAudience().CanReceive, OutboundClient: notify.NewOutboundClient,
		OnDiscard: map[string]func(context.Context, *store.Tx, *rivertype.JobRow) error{requestpolicy.FulfilArgs{}.Kind(): app.requests.NotifyDiscardedFulfilment},
	})
}

func (app *App) notificationAudience() *notifications.Audience {
	return notifications.NewAudience(movie.NotificationAudience{}, tv.NotificationAudience{}, app.requests)
}
