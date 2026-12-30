package movie

import (
	"context"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type NotificationAudience struct{}

func (NotificationAudience) CanReceive(ctx context.Context, client *ent.Client, principal access.Principal, kind contract.EventType, source contract.Source) (bool, error) {
	id, err := strconv.ParseInt(source.Subject.ID, 10, 64)
	if err != nil {
		return false, err
	}
	movie, err := catalogrow.MovieByID(ctx, client, id)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := catalog.Target(ctx, client, movie)
	if err != nil {
		return false, err
	}
	target.OwnerID = source.OwnerID
	return access.Authorize(principal, kind.Permission, &target) == nil, nil
}
