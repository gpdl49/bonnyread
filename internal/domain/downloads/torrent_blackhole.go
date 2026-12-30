package downloads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"

	"github.com/google/uuid"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const DefaultBlackholeSettle = 60

// blackholeDownload submits or observes one Download through the blackhole.
// Its own committed intent replaces the add intent: once it exists, the
// torrent is never written again, only reconciled and observed.
func (work *Submission) blackholeDownload(ctx context.Context, row *ent.Download, connection *torrenttransport.Connection) error {
	binding := *connection.Blackhole
	if work.owner != (model.BlackholeOwner{Node: binding.Node, Namespace: binding.Namespace}) {
		// Another node owns the folders. Its own attempt runs the work.
		return work.retry(ctx, row, "blackhole_owner_elsewhere", work.poll)
	}
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return err
	}
	worker, err := repo.OpenBlackholeWorker(work.store, ctx, binding, work.owner, id, work.fence, work.attempt)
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
func (work *Submission) blackholeWaiting(ctx context.Context, row *ent.Download, id uuid.UUID) error {
	// The max_age download policy in scope decides (DLD-054); saving the
	// blackhole settings rewrites the default one.
	limit, fail, err := blackholeAgePolicy(ctx, work.store.Catalog, row)
	if err != nil {
		return err
	}
	if limit < 0 || id.Version() != 7 {
		return work.blackholeRetry(ctx, row, "blackhole_waiting")
	}
	sec, nsec := id.Time().UnixTime()
	if work.clock().Sub(time.Unix(sec, nsec)) < time.Duration(limit)*time.Second {
		return work.blackholeRetry(ctx, row, "blackhole_waiting")
	}
	if fail {
		if err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget); errors.Is(err, ErrClientTargetChanged) {
			return work.blockTarget(ctx, row)
		} else if err != nil {
			return err
		}
		degraded := work.degraded(ctx, row)
		if err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget); errors.Is(err, ErrClientTargetChanged) {
			return work.blockTarget(ctx, row)
		} else if err != nil {
			return err
		}
		if degraded {
			return work.blackholeRetry(ctx, row, "blackhole_waiting")
		}
		return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "max_age"}, "", 0)
	}
	return work.blackholeRetry(ctx, row, "max_age")
}

// blackholeAgePolicy is the threshold and action of the max_age policy in
// scope for a blackhole Download; a negative threshold means none applies.
// Simulated policies never fail.
func blackholeAgePolicy(ctx context.Context, client *ent.Client, row *ent.Download) (int64, bool, error) {
	policies, simulate, err := LoadPolicies(ctx, client)
	if err != nil {
		return -1, false, err
	}
	caps := dlclient.Caps{Protocol: dlclient.Torrent}
	d, completion := PolicyDownload(row, PolicySubject{Caps: caps, ClientID: PolicyClientTorrent, Blackhole: true}, nil)
	selected, ok := policy.Select(policies, d, caps, completion)[policy.MaxAge]
	if !ok {
		return -1, false, nil
	}
	return selected.AfterSeconds, selected.Action == policy.Fail && !simulate && !selected.Simulate, nil
}

func (work *Submission) blackholeSubmit(ctx context.Context, row *ent.Download, worker *repo.BlackholeWorker) error {
	settings, err := torrenttransport.ReadSettings(ctx, work.store.Catalog)
	if err != nil {
		return err
	}
	if !torrenttransport.HasCredentials(settings) || torrenttransport.Target(torrenttransport.Config(settings)) != row.TorrentTarget {
		return work.blockTarget(ctx, row)
	}
	settle := time.Duration(DefaultBlackholeSettle) * time.Second
	magnets := false
	if settings != nil && settings.Blackhole != nil {
		settle = time.Duration(settings.Blackhole.SettleSeconds) * time.Second
		magnets = settings.Blackhole.SaveMagnetFiles
	}
	if qbittorrent.Magnet(row.NzbURL) {
		if _, ok := metainfo.MagnetHash(row.NzbURL); !magnets || !ok {
			// Without magnet files, a blackhole receives torrent files only.
			return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"}, "", 0)
		}
		return work.blackholePublished(ctx, row, worker, worker.SubmitMagnet(ctx, row.NzbURL, settle))
	}
	data, err := work.fetch(ctx, row)
	if err != nil {
		if ReleaseUnavailable(err) {
			return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: DetailReleaseUnavailable}, "", 0)
		}
		return work.retry(ctx, row, "torrent_fetch_unavailable", work.poll)
	}
	if _, err := metainfo.Identify(bytes.NewReader(data)); err != nil {
		return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"}, "", 0)
	}
	if err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget); errors.Is(err, ErrClientTargetChanged) {
		return work.blockTarget(ctx, row)
	} else if err != nil {
		return err
	}
	return work.blackholePublished(ctx, row, worker, worker.Submit(ctx, data, settle))
}

// blackholePublished records the outcome of one submission.
func (work *Submission) blackholePublished(ctx context.Context, row *ent.Download, worker *repo.BlackholeWorker, err error) error {
	if errors.Is(err, store.ErrStaleClaim) {
		return err
	}
	if err != nil {
		if started, startedErr := worker.Started(ctx); startedErr == nil && started {
			// The intent committed, so publication is reconciled, never retried.
			return work.record(ctx, row, nzbfast.Observation{Phase: "submission_unknown", Detail: "blackhole_publication_unknown"}, "observe", work.poll)
		}
		return work.retry(ctx, row, "blackhole_unavailable", work.poll)
	}
	return work.record(ctx, row, nzbfast.Observation{Phase: "downloading", Detail: "blackhole_published"}, "observe", work.poll)
}

// blackholeRetry keeps the current phase and observes again later.
func (work *Submission) blackholeRetry(ctx context.Context, row *ent.Download, detail string) error {
	action := "observe"
	if row.Phase == "submitting" && detail == "blackhole_unavailable" {
		action = "submit"
	}
	return work.record(ctx, row, nzbfast.Observation{Phase: string(row.Phase), Detail: detail}, action, work.poll)
}

const DefaultBlackholeMaxAge = 7 * 24 * 60 * 60
const MaxBlackholeMaxAge = 365 * 24 * 60 * 60

type BlackholeInput struct {
	WatchDir, CompletedDir       string
	SettleSeconds, MaxAgeSeconds *int64
	MaxAgeAction                 *string
	SaveMagnetFiles              *bool
}

type BlackholeValidationError string

func (err BlackholeValidationError) Error() string { return string(err) }

// blackholeMaxAge is the max_age threshold in seconds; zero is off.
func BlackholeMaxAge(hole *model.BlackholeClient) int64 {
	if hole == nil || hole.MaxAgeSeconds == nil {
		return DefaultBlackholeMaxAge
	}
	return *hole.MaxAgeSeconds
}

func BlackholeMaxAgeAction(hole *model.BlackholeClient) string {
	if hole == nil || hole.MaxAgeAction == "" {
		return "notify"
	}
	return hole.MaxAgeAction
}

// validateBlackhole pins both folders on this node and records this node's
// blackhole identity as the owner.
func ValidateBlackhole(owner model.BlackholeOwner, root string, input BlackholeInput) (*model.BlackholeClient, error) {
	invalid := func(detail string) error { return BlackholeValidationError(detail) }
	if !owner.Valid() {
		return nil, invalid("This node has no blackhole identity.")
	}
	maxAge := int64(DefaultBlackholeMaxAge)
	if input.MaxAgeSeconds != nil {
		maxAge = *input.MaxAgeSeconds
	}
	if maxAge < 0 || maxAge > MaxBlackholeMaxAge {
		return nil, invalid("Enter a maximum age from 0 (off) to 31536000 seconds.")
	}
	action := "notify"
	if input.MaxAgeAction != nil {
		action = *input.MaxAgeAction
	}
	if action != "notify" && action != "fail" {
		return nil, invalid("Choose notify or fail for the maximum age.")
	}
	settle := int64(DefaultBlackholeSettle)
	if input.SettleSeconds != nil {
		settle = *input.SettleSeconds
	}
	if settle < 1 || settle > 86400 {
		return nil, invalid("Enter a settle time from 1 to 86400 seconds.")
	}
	watch, completed := strings.TrimSpace(input.WatchDir), strings.TrimSpace(input.CompletedDir)
	watchPin, err := repo.PinBlackholeRoot(watch)
	if err != nil {
		return nil, invalid("The watch folder must be an existing directory, given as an absolute path without symlinks.")
	}
	completedPin, err := repo.PinBlackholeRoot(completed)
	if err != nil {
		return nil, invalid("The completed folder must be an existing directory, given as an absolute path without symlinks.")
	}
	if completed == root || !pathmap.Within(root, completed) {
		return nil, invalid("The completed folder must be inside the download folder.")
	}
	if watchPin == completedPin || pathmap.Within(watch, completed) || pathmap.Within(completed, watch) {
		return nil, invalid("The watch and completed folders must not overlap.")
	}
	return &model.BlackholeClient{
		WatchDir: watch, CompletedDir: completed, SettleSeconds: settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: string(action), SaveMagnetFiles: input.SaveMagnetFiles != nil && *input.SaveMagnetFiles,
		Node: owner.Node, Namespace: owner.Namespace,
		WatchPin:     model.FileID{Device: watchPin.Device, Inode: watchPin.Inode},
		CompletedPin: model.FileID{Device: completedPin.Device, Inode: completedPin.Inode},
	}, nil
}

// SyncBlackholeAgePolicy writes the blackhole's max_age setting onto the
// default max_age policy (DLD-059): 0 disables it; fail blocklists and
// searches again.
func SyncBlackholeAgePolicy(ctx context.Context, tx *store.Tx, hole *model.BlackholeClient) error {
	if hole == nil {
		return nil
	}
	maxAge, action := BlackholeMaxAge(hole), policy.Notify
	params, err := json.Marshal(policy.ActionParams{})
	if err != nil {
		return err
	}
	if BlackholeMaxAgeAction(hole) == "fail" {
		action = policy.Fail
		if params, err = json.Marshal(policy.ActionParams{Blocklist: true, Search: true}); err != nil {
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
