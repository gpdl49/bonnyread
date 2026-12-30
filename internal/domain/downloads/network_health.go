package downloads

import (
	"context"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
)

const NetworkDegradedEvent = "download_network_degraded"

type NetworkHealth func(context.Context, *ent.Download, health.ProbeDemand) health.NetworkStatus

type clientConnectivity struct {
	status  health.NetworkStatus
	checked time.Time
}

// policyHealth uses the client's own outbound status when available, and
// otherwise combines the listing health with this worker's actual route.
func (c *ClientSnapshots) policyHealth(ctx context.Context, now time.Time, row *ent.Download,
	subject PolicySubject, check NetworkHealth, demand health.ProbeDemand) (policy.Health, health.NetworkStatus) {
	healthState := policy.Health{ClientDegraded: c.Degraded(subject.PollID)}
	var connectivity health.NetworkStatus
	if subject.connectivity != nil && (demand != health.NetworkCached || c.TorrentDisconnected()) {
		connectivity = c.clientConnectivity(ctx, row.TorrentTarget, now, subject.connectivity)
		healthState.ClientDegraded = healthState.ClientDegraded || connectivity.Degraded()
	}
	var network health.NetworkStatus
	if check != nil {
		if healthState.ClientDegraded {
			demand = health.NetworkCached
		}
		network = check(ctx, row, demand)
		if demand == health.NetworkCached && network.Degraded() && !healthState.ClientDegraded {
			network = check(ctx, row, health.NetworkClock)
		}
		healthState.NetworkDegraded = network.Degraded()
	}
	healthState.ResumeAt = network.Resumed
	if connectivity.Resumed.After(healthState.ResumeAt) {
		healthState.ResumeAt = connectivity.Resumed
	}
	if resumed := c.clientResumeAt(subject.PollID); resumed.After(healthState.ResumeAt) {
		healthState.ResumeAt = resumed
	}
	return healthState, network
}

func (c *ClientSnapshots) clientConnectivity(ctx context.Context, target string, now time.Time,
	query func(context.Context) (bool, error)) health.NetworkStatus {
	c.connectivityMu.Lock()
	defer c.connectivityMu.Unlock()
	if now.Sub(c.connectivity.checked) < dlclient.DefaultPollBands.Fast && target == c.connectivityTarget {
		return c.connectivity.status
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	down, err := query(ctx)
	status := health.NetworkStatus{State: "unknown"}
	if target == c.connectivityTarget {
		status.Resumed = c.connectivity.status.Resumed
		if c.connectivity.status.Degraded() && !down {
			status.Resumed = now
		}
	}
	if err != nil && target == c.connectivityTarget && c.connectivity.status.Degraded() {
		status = c.connectivity.status
	}
	if err == nil {
		status.State = "healthy"
		if down {
			status.State, status.Reason = "degraded", "client_disconnected"
		}
	}
	c.connectivityTarget = target
	c.connectivity = clientConnectivity{status: status, checked: now}
	return status
}

// TorrentDisconnected reports the latest client-reported status for this
// node's health check.
func (c *ClientSnapshots) TorrentDisconnected() bool {
	c.connectivityMu.Lock()
	defer c.connectivityMu.Unlock()
	return c.connectivity.status.Degraded()
}

// RememberNetworkOutage persists one piece of evidence in the download's
// history. A later NZBFast failure can use it even on another node.
func RememberNetworkOutage(ctx context.Context, tx *store.Tx, id, reason string) error {
	found, err := HadNetworkOutage(ctx, tx.Catalog, id)
	if err != nil || found {
		return err
	}
	return tx.Catalog.DownloadEvent.Create().SetDownloadID(id).SetType(NetworkDegradedEvent).
		SetReason(reason).Exec(ctx)
}

func HadNetworkOutage(ctx context.Context, db *ent.Client, id string) (bool, error) {
	return db.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ(NetworkDegradedEvent)).Exist(ctx)
}

// seedingUnregisteredTime returns the stored clock and the elapsed time the
// rule may act on. An outage preserves the episode and makes it ineligible.
func seedingUnregisteredTime(row *ent.Download, observed dlclient.Observation, caps dlclient.Caps,
	now time.Time, poll time.Duration, healthState policy.Health) (stored, eligible int64) {
	if healthState.Degraded() {
		return row.UnregisteredSeconds, -1
	}
	if !caps.TrackerStatus || observed.Tracker != dlclient.TrackerUnregistered {
		return 0, 0
	}
	elapsed := healthState.ObservationElapsed(now, row.ObservedAt, poll)
	seconds := row.UnregisteredSeconds + int64(elapsed/time.Second)
	return seconds, seconds
}
