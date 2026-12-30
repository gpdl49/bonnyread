package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// blackholeMode selects the torrent blackhole (DLD-030): Bonnyread writes
// <Download UUID>.torrent into a watch folder, and an external client puts
// the finished payload into a completed folder as <Download UUID> or
// <Download UUID>.<extension>. Only import policies apply; the retention axis
// stays none, and nothing is ever removed from either folder.
const blackholeMode qbittorrent.AuthMode = "blackhole"

const (
	defaultBlackholeSettle = 60
	// defaultBlackholeMaxAge is the seeded max_age threshold (DLD-059).
	defaultBlackholeMaxAge = 7 * 24 * 60 * 60
	maxBlackholeMaxAge     = 365 * 24 * 60 * 60
)

var (
	errBlackholeClient = errors.New("a torrent blackhole has no client API")
	errBlackholeOwner  = errors.New("this node does not own the torrent blackhole")
)

// blackholeConfig is the comparable connection key and target identity of a
// saved blackhole. The settle time is excluded, so editing it does not
// orphan downloads in flight.
func blackholeConfig(hole *model.BlackholeClient) qbittorrent.Config {
	return qbittorrent.Config{URL: hole.WatchDir, Mode: blackholeMode, User: hole.CompletedDir,
		Secret: fmt.Sprintf("%s/%s/%d:%d/%d:%d", hole.Node, hole.Namespace,
			hole.WatchPin.Device, hole.WatchPin.Inode, hole.CompletedPin.Device, hole.CompletedPin.Inode)}
}

func blackholeBinding(hole *model.BlackholeClient) store.BlackholeBinding {
	return store.BlackholeBinding{
		Node: hole.Node, Namespace: hole.Namespace, Watch: hole.WatchDir, Completed: hole.CompletedDir,
		WatchPin:     blackhole.FileID{Device: hole.WatchPin.Device, Inode: hole.WatchPin.Inode},
		CompletedPin: blackhole.FileID{Device: hole.CompletedPin.Device, Inode: hole.CompletedPin.Inode},
	}
}

func blackholeResponse(hole *model.BlackholeClient) *gen.TorrentBlackholeSettings {
	if hole == nil {
		return nil
	}
	settle, maxAge, magnets := hole.SettleSeconds, blackholeMaxAge(hole), hole.SaveMagnetFiles
	action := gen.TorrentBlackholeSettingsMaxAgeAction(blackholeMaxAgeAction(hole))
	return &gen.TorrentBlackholeSettings{WatchDir: hole.WatchDir, CompletedDir: hole.CompletedDir, SettleSeconds: &settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: &action, SaveMagnetFiles: &magnets}
}

// blackholeMaxAge is the max_age threshold in seconds; zero is off.
func blackholeMaxAge(hole *model.BlackholeClient) int64 {
	if hole == nil || hole.MaxAgeSeconds == nil {
		return defaultBlackholeMaxAge
	}
	return *hole.MaxAgeSeconds
}

func blackholeMaxAgeAction(hole *model.BlackholeClient) string {
	if hole == nil || hole.MaxAgeAction == "" {
		return "notify"
	}
	return hole.MaxAgeAction
}

// validateBlackhole pins both folders on this node and records this node's
// blackhole identity as the owner.
func (app *App) validateBlackhole(input gen.TorrentBlackholeSettings) (*model.BlackholeClient, error) {
	invalid := func(detail string) error { return problem(http.StatusUnprocessableEntity, "validation_failed", detail) }
	if !app.blackholeOwner.Valid() {
		return nil, invalid("This node has no blackhole identity.")
	}
	maxAge := int64(defaultBlackholeMaxAge)
	if input.MaxAgeSeconds != nil {
		maxAge = *input.MaxAgeSeconds
	}
	if maxAge < 0 || maxAge > maxBlackholeMaxAge {
		return nil, invalid("Enter a maximum age from 0 (off) to 31536000 seconds.")
	}
	action := gen.TorrentBlackholeSettingsMaxAgeActionNotify
	if input.MaxAgeAction != nil {
		action = *input.MaxAgeAction
	}
	if !action.Valid() {
		return nil, invalid("Choose notify or fail for the maximum age.")
	}
	settle := int64(defaultBlackholeSettle)
	if input.SettleSeconds != nil {
		settle = *input.SettleSeconds
	}
	if settle < 1 || settle > 86400 {
		return nil, invalid("Enter a settle time from 1 to 86400 seconds.")
	}
	watch, completed := strings.TrimSpace(input.WatchDir), strings.TrimSpace(input.CompletedDir)
	watchPin, err := store.PinBlackholeRoot(watch)
	if err != nil {
		return nil, invalid("The watch folder must be an existing directory, given as an absolute path without symlinks.")
	}
	completedPin, err := store.PinBlackholeRoot(completed)
	if err != nil {
		return nil, invalid("The completed folder must be an existing directory, given as an absolute path without symlinks.")
	}
	if completed == app.downloadDir || !pathWithin(app.downloadDir, completed) {
		return nil, invalid("The completed folder must be inside the download folder.")
	}
	if watchPin == completedPin || pathWithin(watch, completed) || pathWithin(completed, watch) {
		return nil, invalid("The watch and completed folders must not overlap.")
	}
	return &model.BlackholeClient{
		WatchDir: watch, CompletedDir: completed, SettleSeconds: settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: string(action), SaveMagnetFiles: input.SaveMagnetFiles != nil && *input.SaveMagnetFiles,
		Node: app.blackholeOwner.Node, Namespace: app.blackholeOwner.Namespace,
		WatchPin:     model.FileID{Device: watchPin.Device, Inode: watchPin.Inode},
		CompletedPin: model.FileID{Device: completedPin.Device, Inode: completedPin.Inode},
	}, nil
}

// blackholeDownloader answers the connection test and the free-space probe.
// The lifecycle never sends it client operations.
type blackholeDownloader struct {
	binding store.BlackholeBinding
	owner   store.BlackholeOwner
}

func (c blackholeDownloader) CloseIdleConnections() {}

func (c blackholeDownloader) Version(context.Context) (string, error) {
	if c.owner != (store.BlackholeOwner{Node: c.binding.Node, Namespace: c.binding.Namespace}) {
		return "", errBlackholeOwner
	}
	for _, root := range []struct {
		path string
		pin  blackhole.FileID
	}{{c.binding.Watch, c.binding.WatchPin}, {c.binding.Completed, c.binding.CompletedPin}} {
		if pin, err := store.PinBlackholeRoot(root.path); err != nil || pin != root.pin {
			return "", errors.New("blackhole folder missing or replaced")
		}
	}
	return "blackhole", nil
}

func (c blackholeDownloader) EnsureCategory(ctx context.Context, _ string) error {
	_, err := c.Version(ctx)
	return err
}

func (blackholeDownloader) Add(context.Context, qbittorrent.AddRequest) (string, error) {
	return "", errBlackholeClient
}

func (blackholeDownloader) List(context.Context, string, string) ([]qbittorrent.Torrent, error) {
	return nil, errBlackholeClient
}

func (blackholeDownloader) FreeSpace(context.Context) (qbittorrent.Space, error) {
	return qbittorrent.Space{}, errBlackholeClient
}

func (blackholeDownloader) Remove(context.Context, string, bool) error { return errBlackholeClient }

// blackholeDownload submits or observes one Download through the blackhole.
// Its own committed intent replaces the add intent: once it exists, the
// torrent is never written again, only reconciled and observed.
func (work attempt) blackholeDownload(ctx context.Context, row *ent.Download, connection *torrentConnection) error {
	binding := *connection.blackhole
	if work.app.blackholeOwner != (store.BlackholeOwner{Node: binding.Node, Namespace: binding.Namespace}) {
		// Another node owns the folders. Its own attempt runs the work.
		return work.torrentRetry(ctx, row, "blackhole_owner_elsewhere", observationDelay)
	}
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return err
	}
	worker, err := work.app.store.OpenBlackholeWorker(ctx, binding, work.app.blackholeOwner, id, work.fence, work.job.JobRow)
	if errors.Is(err, store.ErrStaleClaim) {
		return err
	}
	if err != nil {
		return work.blackholeRetry(ctx, row, "blackhole_unavailable")
	}
	started, err := worker.Started(ctx)
	if err != nil {
		return err
	}
	if !started {
		return work.blackholeSubmit(ctx, row, worker)
	}
	entry, err := worker.Poll(ctx)
	switch {
	case errors.Is(err, store.ErrStaleClaim):
		return err
	case err != nil:
		return work.blackholeRetry(ctx, row, "blackhole_observation_unavailable")
	case entry == "":
		return work.blackholeWaiting(ctx, row, id)
	}
	return work.recordObservation(ctx, row, nzbfast.Observation{Phase: "importing", Detail: "blackhole_complete",
		Storage: filepath.Join(binding.Completed, entry)})
}

// blackholeWaiting applies the max_age policy (DLD-054, DLD-059) while no
// settled entry exists. The clock is the wall time since the grab, which the
// Download's UUIDv7 records. notify keeps waiting with detail max_age, whose
// first appearance sends one notification; fail fails the download.
func (work attempt) blackholeWaiting(ctx context.Context, row *ent.Download, id uuid.UUID) error {
	// The max_age download policy in scope decides (DLD-054); saving the
	// blackhole settings rewrites the default one.
	limit, fail, err := blackholeAgePolicy(ctx, work.app.store.Catalog, row)
	if err != nil {
		return err
	}
	if limit < 0 || id.Version() != 7 {
		return work.blackholeRetry(ctx, row, "blackhole_waiting")
	}
	sec, nsec := id.Time().UnixTime()
	if time.Since(time.Unix(sec, nsec)) < time.Duration(limit)*time.Second {
		return work.blackholeRetry(ctx, row, "blackhole_waiting")
	}
	if fail {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "max_age"}, nil, "", 0)
	}
	return work.blackholeRetry(ctx, row, "max_age")
}

// blackholeAgePolicy is the threshold and action of the max_age policy in
// scope for a blackhole Download; a negative threshold means none applies.
// Simulated policies never fail.
func blackholeAgePolicy(ctx context.Context, client *ent.Client, row *ent.Download) (int64, bool, error) {
	policies, simulate, err := loadDownloadPolicies(ctx, client)
	if err != nil {
		return -1, false, err
	}
	caps := dlclient.Caps{Protocol: dlclient.Torrent}
	d, completion := policyDownload(row, policySubject{caps: caps, clientID: policyClientTorrent, blackhole: true}, nil)
	selected, ok := policy.Select(policies, d, caps, completion)[policy.MaxAge]
	if !ok {
		return -1, false, nil
	}
	return selected.AfterSeconds, selected.Action == policy.Fail && !simulate && !selected.Simulate, nil
}

// syncBlackholeAgePolicy writes the blackhole's max_age setting onto the
// default max_age policy (DLD-059): 0 disables it; fail blocklists and
// searches again.
func syncBlackholeAgePolicy(ctx context.Context, tx *store.Tx, hole *model.BlackholeClient) error {
	if hole == nil {
		return nil
	}
	maxAge, action := blackholeMaxAge(hole), policy.Notify
	params, err := encodeJSON(policy.ActionParams{})
	if err != nil {
		return err
	}
	if blackholeMaxAgeAction(hole) == "fail" {
		action = policy.Fail
		if params, err = encodeJSON(policy.ActionParams{Blocklist: true, Search: true}); err != nil {
			return err
		}
	}
	update := tx.Catalog.DownloadPolicy.Update().Where(downloadpolicy.IDEQ(policy.DefaultBlackholeAgeID)).
		SetEnabled(maxAge > 0).SetAction(downloadpolicy.Action(action)).SetActionParams(params)
	if maxAge > 0 {
		update.SetAfterSeconds(maxAge)
	}
	_, err = update.Save(ctx)
	return err
}

func (work attempt) blackholeSubmit(ctx context.Context, row *ent.Download, worker *store.BlackholeWorker) error {
	settings, err := readTorrentSettings(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	settle := time.Duration(defaultBlackholeSettle) * time.Second
	magnets := false
	if settings != nil && settings.Blackhole != nil {
		settle = time.Duration(settings.Blackhole.SettleSeconds) * time.Second
		magnets = settings.Blackhole.SaveMagnetFiles
	}
	if qbittorrent.Magnet(row.NzbURL) {
		if _, ok := metainfo.MagnetHash(row.NzbURL); !magnets || !ok {
			// Without magnet files, a blackhole receives torrent files only.
			return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"}, nil, "", 0)
		}
		return work.blackholePublished(ctx, row, worker, worker.SubmitMagnet(ctx, row.NzbURL, settle))
	}
	data, err := work.app.managed.FetchManagedPayload(ctx, row, true)
	if err != nil {
		return work.torrentRetry(ctx, row, "torrent_fetch_unavailable", observationDelay)
	}
	if _, err := metainfo.Identify(bytes.NewReader(data)); err != nil {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"}, nil, "", 0)
	}
	return work.blackholePublished(ctx, row, worker, worker.Submit(ctx, data, settle))
}

// blackholePublished records the outcome of one submission.
func (work attempt) blackholePublished(ctx context.Context, row *ent.Download, worker *store.BlackholeWorker, err error) error {
	if errors.Is(err, store.ErrStaleClaim) {
		return err
	}
	if err != nil {
		if started, startedErr := worker.Started(ctx); startedErr == nil && started {
			// The intent committed, so publication is reconciled, never retried.
			return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "submission_unknown", Detail: "blackhole_publication_unknown"}, nil, "observe", observationDelay)
		}
		return work.torrentRetry(ctx, row, "blackhole_unavailable", observationDelay)
	}
	return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "downloading", Detail: "blackhole_published"}, nil, "observe", observationDelay)
}

// blackholeRetry keeps the current phase and observes again later.
func (work attempt) blackholeRetry(ctx context.Context, row *ent.Download, detail string) error {
	action := "observe"
	if row.Phase == "submitting" && detail == "blackhole_unavailable" {
		action = "submit"
	}
	return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: string(row.Phase), Detail: detail}, nil, action, observationDelay)
}
