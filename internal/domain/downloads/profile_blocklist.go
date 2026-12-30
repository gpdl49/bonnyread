package downloads

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Blocklist (EVL-058, DLD-090, 07-profiles §3.8.1). A failed grab
// blocklists the release by its stable identity: the info hash for
// torrents, (indexer, key) for managed and fixture results; (title, size) is
// a fallback only when both sides know the size.

const FixtureIndexerID = "fixture-newznab"

// blockKey is the stable identity of a release.
type BlockKey struct{ Indexer, Key string }

// identityOf maps a stored result ID to its identity. Managed results carry
// "managed:<indexer>:<key>"; fixture results are the fixture GUID.
func BlockIdentity(resultID, indexerID string) BlockKey {
	if raw, ok := strings.CutPrefix(resultID, "managed:"); ok {
		if id, key, found := strings.Cut(raw, ":"); found {
			return BlockKey{id, key}
		}
	}
	if indexerID == "" {
		indexerID = FixtureIndexerID
	}
	return BlockKey{indexerID, resultID}
}

type BlockIndex struct {
	byKey   map[BlockKey]*ent.Blocklist
	byHash  map[string]*ent.Blocklist
	byTitle map[string][]*ent.Blocklist
}

func LoadBlocklist(ctx context.Context, client *ent.Client, now time.Time) (*BlockIndex, error) {
	rows, err := client.Blocklist.Query().Where(blocklist.Or(blocklist.ExpiresAtIsNil(), blocklist.ExpiresAtGT(now))).All(ctx)
	if err != nil {
		return nil, err
	}
	index := &BlockIndex{byKey: map[BlockKey]*ent.Blocklist{}, byHash: map[string]*ent.Blocklist{}, byTitle: map[string][]*ent.Blocklist{}}
	for _, row := range rows {
		index.byKey[BlockKey{row.IndexerID, row.ReleaseKey}] = row
		if row.InfoHash != "" {
			index.byHash[row.InfoHash] = row
		}
		if row.SizeBytes != nil {
			index.byTitle[strings.ToLower(row.Title)] = append(index.byTitle[strings.ToLower(row.Title)], row)
		}
	}
	return index, nil
}

func (b *BlockIndex) Lookup(r evaluate.Release) (evaluate.Block, bool) {
	// The info hash is the torrent identity across indexers (DLD-090).
	if hash := evaluation.NormalInfoHash(r.InfoHash); hash != "" {
		if row, ok := b.byHash[hash]; ok {
			return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
		}
	}
	if row, ok := b.byKey[BlockIdentity(r.ID, r.IndexerID)]; ok {
		return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
	}
	if r.Size > 0 {
		for _, row := range b.byTitle[strings.ToLower(r.Title)] {
			if *row.SizeBytes == r.Size {
				return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
			}
		}
	}
	return evaluate.Block{}, false
}

// blocklistDownload records the release of a failed Download. It is
// idempotent per Download.
func BlocklistDownload(ctx context.Context, tx *store.Tx, row *ent.Download, reason string, torrent ...bool) error {
	protocol := blocklist.ProtocolUsenet
	if len(torrent) > 0 && torrent[0] {
		protocol = blocklist.ProtocolTorrent
	}
	return BlocklistRelease(ctx, tx, row, reason, protocol, KnownPublic(row.Private), time.Now())
}

// blocklistRelease records the release of a failed Download with its
// identity, size and targets (DLD-090) and the expiry of the user's rule for
// the reason, else the DLD-091 default for its protocol and privacy. It is
// idempotent per Download.
func BlocklistRelease(ctx context.Context, tx *store.Tx, row *ent.Download, reason string, protocol blocklist.Protocol, public bool, now time.Time) error {
	exists, err := tx.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil || exists {
		return err
	}
	identity := BlockIdentity(row.ReleaseID, "")
	targets, err := Targets(ctx, tx, row.ID)
	if err != nil {
		return err
	}
	scope := make([]model.BlocklistTarget, 0, len(targets))
	// item_id is for display: the Download's one item, if all targets share it.
	var itemID *int64
	for i, target := range targets {
		scope = append(scope, model.BlocklistTarget{ItemID: target.ItemID, SlotDefinitionID: target.SlotDefinitionID})
		switch {
		case i == 0:
			id := target.ItemID
			itemID = &id
		case itemID != nil && *itemID != target.ItemID:
			itemID = nil
		}
	}
	hash := ""
	if protocol == blocklist.ProtocolTorrent {
		hash = evaluation.NormalInfoHash(row.ClientID)
	}
	expires, err := BlocklistExpiry(ctx, tx.Catalog, protocol, public, reason, now)
	if err != nil {
		return err
	}
	create := tx.Catalog.Blocklist.Create().SetProtocol(protocol).SetIndexerID(identity.Indexer).
		SetReleaseKey(identity.Key).SetTitle(row.ReleaseTitle).SetReason(reason).SetNillableItemID(itemID).
		SetDownloadID(row.ID).SetInfoHash(hash).SetNillableExpiresAt(expires)
	if row.ReleaseSizeBytes != nil && *row.ReleaseSizeBytes > 0 {
		create.SetSizeBytes(*row.ReleaseSizeBytes)
	}
	if len(scope) > 0 {
		create.SetTargets(scope)
	}
	saved, err := create.Save(ctx)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "activity", "resource.changed", map[string]any{
		"type": "resource.changed", "resource": "blocklist", "id": strconv.FormatInt(saved.ID, 10), "action": "created", "version": int64(1),
	})
}

// blocklistExpiry is the expiry of a new entry: the user's rule for the
// reason when one is set, else the DLD-091 default.
func BlocklistExpiry(ctx context.Context, client *ent.Client, protocol blocklist.Protocol, public bool, reason string, now time.Time) (*time.Time, error) {
	rule, err := client.BlocklistExpiry.Get(ctx, reason)
	if ent.IsNotFound(err) {
		return evaluation.BlocklistExpiration(protocol, public, reason, now), nil
	}
	if err != nil {
		return nil, err
	}
	if rule.ExpireAfterSeconds == nil {
		return nil, nil
	}
	expires := now.UTC().Add(time.Duration(*rule.ExpireAfterSeconds) * time.Second)
	return &expires, nil
}

// releaseBlocked reports whether a stored release is blocklisted now.
func ReleaseBlocked(ctx context.Context, client *ent.Client, release model.Release, indexerID string) (bool, error) {
	index, err := LoadBlocklist(ctx, client, time.Now())
	if err != nil {
		return false, err
	}
	_, blocked := index.Lookup(evaluate.Release{ID: release.ID, Title: release.Title, IndexerID: indexerID, Size: release.SizeBytes})
	return blocked, nil
}
