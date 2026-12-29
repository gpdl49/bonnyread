package acquisition

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
)

// LinkResolver is the optional DDL driver capability of ACQ-010: at grab time,
// not search time (ACQ-156), it resolves a release's link groups into a plan
// the core streams. No P1 driver implements it; DDL is phase 3 (D11).
type LinkResolver interface {
	Resolve(ctx context.Context, release *Release) (payload.Plan, error)
}

// ResolveRelease is the grab-time resolve step for a release that carries
// link groups. It returns payload.ErrDDLInactive when the release has none or
// when no host resolver is configured, which is always the case in P1.
func ResolveRelease(ctx context.Context, release *Release, hosts payload.HostResolver, prefs payload.Preferences) (payload.Plan, error) {
	if release == nil || len(release.LinkGroups) == 0 {
		return payload.Plan{}, payload.ErrDDLInactive
	}
	return payload.Resolve(ctx, payload.LinkGroups{Groups: release.LinkGroups}, hosts, prefs)
}
