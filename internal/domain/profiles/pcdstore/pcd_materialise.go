package pcdstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The PCD materialiser (07-profiles §3.16, PRF-026, PRF-087) projects the
// effective state of one database into the rows evaluation reads: custom
// formats with their conditions, quality profiles with their scores, delay
// profiles and the media-management presets. It reconciles the whole database against the stored rows
// and writes only what differs, so it runs after every pull and every user
// write of the database's entities and publishes profiles.changed only
// when an effective row changed (PRF-045).
//
// Materialised rows carry origin upstream or detached and the entity id in
// pcd_entity_id. Their names are qualified as <short name>/<name>
// (PRF-053, PRF-054), so equal names in two databases and local rows do not
// collide. Regex patterns are inlined into their conditions; a condition
// whose regex, value or domain is unusable never matches (PRF-025), and a
// profile item with an unknown quality is inert. Profiles are materialised
// for movies and TV (one row per kind). only_usenet and only_torrent set
// only_protocol. Delay tags are stored; tag-scoped resolution waits for title tags.

// pcdMaterialiseProblem prefixes problem codes the materialiser owns; a run
// replaces them and keeps the decoder's.
const pcdMaterialiseProblem = "materialise_"

// Payloads of a condition that can never match: no title contains a
// character outside every class, no enum fact has this value, and no size
// or year is negative.
var (
	neverPattern = `[^\s\S]`
	neverValue   = "bonnyread-unusable-value"
	neverBound   = -1.0
)

type pcdEffective struct {
	row       *ent.PcdEntity
	effective map[string]merge.Value
	problems  []model.PcdProblem
}

func (e *pcdEffective) get(path string) (any, bool) {
	v, ok := e.effective[path]
	if !ok || v.IsAbsent() {
		return nil, false
	}
	var out any
	if json.Unmarshal(v.JSON(), &out) != nil {
		return nil, false
	}
	return out, true
}

func (e *pcdEffective) str(path string) string {
	v, _ := e.get(path)
	s, _ := v.(string)
	return s
}

func (e *pcdEffective) num(path string, fallback int) int {
	v, ok := e.get(path)
	if f, isNum := v.(float64); ok && isNum {
		return int(f)
	}
	return fallback
}

func (e *pcdEffective) flag(path string) bool {
	v, _ := e.get(path)
	b, _ := v.(bool)
	return b
}

func (e *pcdEffective) problem(code, path, format string, args ...any) {
	e.problems = append(e.problems, model.PcdProblem{Code: pcdMaterialiseProblem + code, Path: path, Detail: fmt.Sprintf(format, args...)})
}

// keyed lists the members of a field[key] path family, sorted by key.
func (e *pcdEffective) keyed(field string) []string {
	var keys []string
	prefix := field + "["
	for path := range e.effective {
		if key, ok := strings.CutPrefix(path, prefix); ok && strings.HasSuffix(key, "]") {
			keys = append(keys, strings.TrimSuffix(key, "]"))
		}
	}
	slices.Sort(keys)
	return keys
}

type pcdCondition struct {
	name, typ, domain string
	negate, required  bool
	payload           model.ConditionPayload
}

type pcdScore struct {
	format int64 // custom format row id
	domain string
	score  int
}

// PcdMaterialised summarises one materialiser run.
type PcdMaterialised struct {
	Changed    bool
	ProfileIDs []int64
}

// MaterialisePcd reconciles the effective rows of one database.
func (repo *Repository) MaterialisePcd(ctx context.Context, tx *store.Tx, databaseID int64) (PcdMaterialised, error) {
	var out PcdMaterialised
	database, err := tx.Catalog.PcdDatabase.Get(ctx, databaseID)
	if err != nil {
		return out, err
	}
	all, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID)).All(ctx)
	if err != nil {
		return out, err
	}
	patchRows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.HasEntityWith(pcdentity.DatabaseID(databaseID))).All(ctx)
	if err != nil {
		return out, err
	}
	patchesBy := map[int64][]*ent.PcdPatch{}
	for _, p := range patchRows {
		patchesBy[p.EntityID] = append(patchesBy[p.EntityID], p)
	}
	entityIDs := make([]int64, 0, len(all))
	live := map[int64]*pcdEffective{}
	for _, row := range all {
		entityIDs = append(entityIDs, row.ID)
		// A tombstoned entity (removed upstream, not detached) has no rows.
		if row.Origin == pcdentity.OriginUpstream && !row.UpstreamPresent {
			continue
		}
		state, err := entityState(row, patchesBy[row.ID])
		if err != nil {
			return out, err
		}
		state.Strategy = merge.Strategy(database.ConflictStrategy)
		effective, ok, err := EffectivePcdDoc(state)
		if err != nil {
			return out, fmt.Errorf("entity %d: %w", row.ID, err)
		}
		if !ok {
			continue // deleted by an entity-level delete patch
		}
		live[row.ID] = &pcdEffective{row: row, effective: effective}
	}
	m := &materialiser{tx: tx, formatFacts: repo.formatFacts, database: database, live: live, entityIDs: entityIDs, changedProfiles: map[int64]bool{}}
	if err := m.formats(ctx); err != nil {
		return out, err
	}
	if err := m.delays(ctx); err != nil {
		return out, err
	}
	if err := m.profiles(ctx); err != nil {
		return out, err
	}
	if err := m.presets(ctx); err != nil {
		return out, err
	}
	if err := m.storeProblems(ctx); err != nil {
		return out, err
	}
	out.Changed = m.changed
	out.ProfileIDs = slices.Sorted(maps.Keys(m.changedProfiles))
	if !out.Changed {
		return out, nil
	}
	return out, tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{
		"type": "profiles.changed", "kind": "profile_database", "databaseId": databaseID, "profileIds": out.ProfileIDs,
	})
}

type materialiser struct {
	formatFacts FormatFacts
	tx          *store.Tx
	database    *ent.PcdDatabase
	live        map[int64]*pcdEffective
	entityIDs   []int64
	// formatRows maps a custom format entity id to its row id.
	formatRows      map[int64]int64
	delayRows       map[int64]int64 // delay profile entity id to row id
	changedFormats  map[int64]bool  // row ids
	changedProfiles map[int64]bool  // row ids
	changed         bool
}

func (m *materialiser) name(e *pcdEffective) string {
	name := e.str("name")
	if name == "" {
		name = e.row.Name
	}
	return m.database.ShortName + "/" + name
}

func origin(e *pcdEffective) string {
	if e.row.Origin == pcdentity.OriginDetached {
		return "detached"
	}
	return "upstream"
}

func (m *materialiser) of(kind pcdentity.Kind) []*pcdEffective {
	var out []*pcdEffective
	for _, e := range m.live {
		if e.row.Kind == kind {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *pcdEffective) int { return cmp.Compare(a.row.ID, b.row.ID) })
	return out
}

// formats reconciles custom formats and their conditions.
func (m *materialiser) formats(ctx context.Context) error {
	tx := m.tx
	rows, err := tx.Catalog.CustomFormat.Query().Where(customformat.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	existing := map[int64]*ent.CustomFormat{}
	for _, row := range rows {
		existing[*row.PcdEntityID] = row
	}
	m.formatRows = map[int64]int64{}
	m.changedFormats = map[int64]bool{}
	for _, e := range m.of(pcdentity.KindCustomFormat) {
		name := m.name(e)
		conditions := m.conditions(e)
		e.checkFormatTests(ctx, m.formatFacts, conditions)
		row := existing[e.row.ID]
		delete(existing, e.row.ID)
		if row == nil {
			if taken, err := tx.Catalog.CustomFormat.Query().Where(customformat.Name(name)).Exist(ctx); err != nil {
				return err
			} else if taken {
				e.problem("name_taken", "name", "another custom format is named %q, so this one is not in effect", name)
				continue
			}
			row, err = tx.Catalog.CustomFormat.Create().SetName(name).SetDescription(e.str("description")).
				SetIncludeInRename(e.flag("include_in_rename")).SetOrigin(customformat.Origin(origin(e))).
				SetPcdEntityID(e.row.ID).Save(ctx)
			if err != nil {
				return err
			}
			if err := m.writeConditions(ctx, row.ID, conditions); err != nil {
				return err
			}
			m.formatRows[e.row.ID] = row.ID
			m.changedFormats[row.ID], m.changed = true, true
			continue
		}
		m.formatRows[e.row.ID] = row.ID
		stored, err := tx.Catalog.CustomFormatCondition.Query().Where(customformatcondition.CustomFormatID(row.ID)).
			Order(ent.Asc(customformatcondition.FieldPosition)).All(ctx)
		if err != nil {
			return err
		}
		same := row.Name == name && row.Description == e.str("description") && row.IncludeInRename == e.flag("include_in_rename") &&
			string(row.Origin) == origin(e) && sameConditions(stored, conditions)
		if same {
			continue
		}
		if row.Name != name {
			if taken, err := tx.Catalog.CustomFormat.Query().Where(customformat.Name(name), customformat.IDNEQ(row.ID)).Exist(ctx); err != nil {
				return err
			} else if taken {
				e.problem("name_taken", "name", "another custom format is named %q; the previous name stays", name)
				name = row.Name
			}
		}
		if err := tx.Catalog.CustomFormat.UpdateOne(row).SetName(name).SetDescription(e.str("description")).
			SetIncludeInRename(e.flag("include_in_rename")).SetOrigin(customformat.Origin(origin(e))).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.CustomFormatCondition.Delete().Where(customformatcondition.CustomFormatID(row.ID)).Exec(ctx); err != nil {
			return err
		}
		if err := m.writeConditions(ctx, row.ID, conditions); err != nil {
			return err
		}
		m.changedFormats[row.ID], m.changed = true, true
	}
	// Rows of tombstoned or deleted entities. Their scores cascade, so the
	// profiles that scored them change.
	for _, row := range existing {
		scored, err := tx.Catalog.ProfileScore.Query().Where(profilescore.CustomFormatID(row.ID)).All(ctx)
		if err != nil {
			return err
		}
		for _, s := range scored {
			m.changedProfiles[s.QualityProfileID] = true
		}
		if err := tx.Catalog.CustomFormat.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		m.changed = true
	}
	return nil
}

func (m *materialiser) writeConditions(ctx context.Context, formatID int64, conditions []pcdCondition) error {
	if len(conditions) == 0 {
		return nil
	}
	creates := make([]*ent.CustomFormatConditionCreate, 0, len(conditions))
	for i, c := range conditions {
		creates = append(creates, m.tx.Catalog.CustomFormatCondition.Create().SetCustomFormatID(formatID).SetPosition(i).
			SetName(c.name).SetType(c.typ).SetDomain(c.domain).SetNegate(c.negate).SetRequired(c.required).SetPayload(c.payload))
	}
	return m.tx.Catalog.CustomFormatCondition.CreateBulk(creates...).Exec(ctx)
}

func sameConditions(stored []*ent.CustomFormatCondition, want []pcdCondition) bool {
	if len(stored) != len(want) {
		return false
	}
	for i, s := range stored {
		w := want[i]
		a, _ := json.Marshal(s.Payload)
		b, _ := json.Marshal(w.payload)
		if s.Name != w.name || s.Type != w.typ || s.Domain != w.domain || s.Negate != w.negate || s.Required != w.required || string(a) != string(b) {
			return false
		}
	}
	return true
}

// conditions maps the effective conditions of a custom format to rows.
func (m *materialiser) conditions(e *pcdEffective) []pcdCondition {
	var out []pcdCondition
	for _, key := range e.keyed("conditions") {
		path := "conditions[" + key + "]"
		raw, _ := e.get(path)
		doc, _ := raw.(map[string]any)
		c := pcdCondition{name: key, domain: "*"}
		c.typ, _ = doc["type"].(string)
		c.negate, _ = doc["negate"].(bool)
		c.required, _ = doc["required"].(bool)
		usable := true
		switch d := doc["domain"].(type) {
		case string:
			c.domain = d
		default:
			usable = false
		}
		// Radarr has no release types and Sonarr no quality modifiers, so
		// Profilarr compiles these conditions for one arr only.
		switch {
		case c.typ == "quality_modifier" && c.domain == "*":
			c.domain = string(merge.DomainMovie)
		case c.typ == "release_type" && c.domain == "*":
			c.domain = string(merge.DomainTV)
		}
		switch c.typ {
		case "release_title", "release_group", "edition":
			pattern, ok := m.pattern(doc["regex"])
			if !ok {
				usable = false
				break
			}
			c.payload.Patterns = []string{pattern}
		case "source", "resolution", "quality_modifier", "release_type", "indexer_flag":
			value, ok := doc["value"].(string)
			if !ok || value == "" {
				usable = false
				break
			}
			c.payload.Values = []string{value}
		case "language":
			value, ok := doc["value"].(string)
			if !ok || value == "" {
				usable = false
				break
			}
			c.payload.Values = []string{value}
			c.payload.Except, _ = doc["except"].(bool)
		case "size", "year":
			c.payload.Min, c.payload.Max = bounds(doc)
			if c.payload.Min == nil && c.payload.Max == nil {
				usable = false
			}
		default:
			switch pcdcodec.Announce(c.typ) {
			case pcdcodec.AnnouncePattern:
				pattern, ok := m.pattern(doc["regex"])
				if !ok {
					usable = false
					break
				}
				c.payload.Patterns = []string{pattern}
			case pcdcodec.AnnounceRange:
				lo, hi := bounds(doc)
				if lo == nil && hi == nil || lo != nil && hi != nil && *lo > *hi {
					usable = false
					break
				}
				c.payload.Min, c.payload.Max = lo, hi
			case pcdcodec.AnnounceValues:
				payload, ok := announceValues(c.typ, doc["values"])
				if !ok {
					usable = false
					break
				}
				// Evaluation knows an indexer by tag or local id, not by
				// definition id (PRF-070). The values are alternatives, so
				// dropping some would change what the condition means.
				if c.typ == "indexer" && slices.ContainsFunc(payload.Values, func(v string) bool {
					return !strings.HasPrefix(v, pcdcodec.IndexerTagPrefix)
				}) {
					e.problem("indexer_not_portable", path, "only indexer tags can be evaluated; the condition never matches")
					c.negate, c.payload = false, neverPayload(c.typ)
					out = append(out, c)
					continue
				}
				c.payload = payload
			case pcdcodec.AnnounceFlag:
			default:
				usable = false
			}
		}
		if !usable {
			// PRF-025: an unusable condition never matches, whatever its
			// negation.
			e.problem("condition_unusable", path, "the condition cannot be evaluated and never matches")
			c.negate, c.payload = false, neverPayload(c.typ)
			if c.typ == "" || !knownConditionType(c.typ) {
				c.typ = "release_title"
				c.payload = neverPayload(c.typ)
			}
		}
		out = append(out, c)
	}
	return out
}

func knownConditionType(typ string) bool {
	switch typ {
	case "release_title", "release_group", "edition", "source", "resolution", "quality_modifier", "release_type",
		"indexer_flag", "language", "size", "year":
		return true
	}
	// A scene condition has no parameter that could be made unmatchable.
	shape := pcdcodec.Announce(typ)
	return shape != pcdcodec.NotAnnounce && shape != pcdcodec.AnnounceFlag
}

func bounds(doc map[string]any) (lo, hi *float64) {
	if v, ok := doc["min"].(float64); ok {
		lo = &v
	}
	if v, ok := doc["max"].(float64); ok {
		hi = &v
	}
	return lo, hi
}

// announceValues maps the values of an announce condition to what the engine
// reads: enumerated values and indexer scopes as they are, category and
// tracker tags, which the engine matches by pattern, as whole-value patterns.
func announceValues(typ string, raw any) (model.ConditionPayload, bool) {
	list, _ := raw.([]any)
	var values []string
	for _, item := range list {
		value, ok := item.(string)
		if !ok || !pcdcodec.AnnounceValueKnown(typ, value) {
			return model.ConditionPayload{}, false
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return model.ConditionPayload{}, false
	}
	if typ == "category" || typ == "tracker_tags" {
		for i, value := range values {
			values[i] = "^(?:" + regexp.QuoteMeta(value) + ")$"
		}
		return model.ConditionPayload{Patterns: values}, true
	}
	return model.ConditionPayload{Values: values}, true
}

func neverPayload(typ string) model.ConditionPayload {
	switch typ {
	case "size", "year", "freeleech_percent", "seeders", "leechers", "age":
		lo, hi := neverBound, neverBound
		return model.ConditionPayload{Min: &lo, Max: &hi}
	case "source", "resolution", "quality_modifier", "release_type", "indexer_flag", "language",
		"announce_type", "origin", "protocol", "indexer":
		return model.ConditionPayload{Values: []string{neverValue}}
	}
	return model.ConditionPayload{Patterns: []string{neverPattern}}
}

// pattern resolves a regex reference to its effective pattern. A missing
// regex, or one whose pattern did not compile, is unusable.
func (m *materialiser) pattern(ref any) (string, bool) {
	id, ok := ref.(float64)
	if !ok {
		return "", false
	}
	e := m.live[int64(id)]
	if e == nil || e.row.Kind != pcdentity.KindRegex {
		return "", false
	}
	for _, p := range e.row.Problems {
		if p.Code == "pattern_compile" {
			return "", false
		}
	}
	pattern := e.str("pattern")
	return pattern, pattern != ""
}

// delays reconciles delay profiles. PCD delays are minutes; the extension
// schema's delay_seconds replaces them.
func (m *materialiser) delays(ctx context.Context) error {
	tx := m.tx
	rows, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	existing := map[int64]*ent.DelayProfile{}
	for _, row := range rows {
		existing[*row.PcdEntityID] = row
	}
	for _, e := range m.of(pcdentity.KindDelayProfile) {
		name := m.name(e)
		row := existing[e.row.ID]
		delete(existing, e.row.ID)
		protocol, only := delayprofile.PreferredProtocolUsenet, false
		switch preferred := e.protocol(); preferred {
		case "prefer_torrent":
			protocol = delayprofile.PreferredProtocolTorrent
		case "only_torrent":
			protocol, only = delayprofile.PreferredProtocolTorrent, true
		case "prefer_usenet", "":
		case "only_usenet":
			only = true
		default:
			e.problem("unsupported_value", "protocol", "unknown protocol %q is read as prefer_usenet", preferred)
		}
		usenet := int64(max(e.num("usenet_delay", 0), 0)) * 60
		torrent := int64(max(e.num("torrent_delay", 0), 0)) * 60
		ddl := int64(0)
		if raw, ok := e.get("delay_seconds"); ok {
			if seconds, ok := raw.(map[string]any); ok {
				get := func(key string) int64 {
					n, _ := seconds[key].(float64)
					return int64(max(n, 0))
				}
				usenet, torrent, ddl = get("usenet"), get("torrent"), get("ddl")
			}
		}
		tags, slots := e.keyed("tags"), e.keyed("slots")
		bypass, _ := e.get("bypass")
		b, _ := bypass.(map[string]any)
		highest, _ := b["bypass_if_highest_quality"].(bool)
		above, _ := b["bypass_if_above_custom_format_score"].(bool)
		minScore, _ := b["minimum_custom_format_score"].(float64)
		if row == nil {
			if taken, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.Name(name)).Exist(ctx); err != nil {
				return err
			} else if taken {
				e.problem("name_taken", "name", "another delay profile is named %q, so this one is not in effect", name)
				continue
			}
			if err := tx.Catalog.DelayProfile.Create().SetName(name).SetPreferredProtocol(protocol).SetOnlyProtocol(only).SetUsenetDelaySeconds(usenet).
				SetTorrentDelaySeconds(torrent).SetBypassIfHighestQuality(highest).SetBypassIfAboveScore(above).
				SetBypassMinScore(int(minScore)).SetDdlDelaySeconds(ddl).SetTags(tags).SetSlots(slots).
				SetOrigin(delayprofile.Origin(origin(e))).SetPcdEntityID(e.row.ID).Exec(ctx); err != nil {
				return err
			}
			m.changed = true
			continue
		}
		if row.Name == name && row.PreferredProtocol == protocol && row.OnlyProtocol == only && row.UsenetDelaySeconds == usenet && row.TorrentDelaySeconds == torrent &&
			row.BypassIfHighestQuality == highest && row.BypassIfAboveScore == above && row.BypassMinScore == int(minScore) &&
			row.DdlDelaySeconds == ddl && slices.Equal(row.Tags, tags) && slices.Equal(row.Slots, slots) && string(row.Origin) == origin(e) {
			continue
		}
		if err := tx.Catalog.DelayProfile.UpdateOne(row).SetName(name).SetPreferredProtocol(protocol).SetOnlyProtocol(only).SetUsenetDelaySeconds(usenet).
			SetTorrentDelaySeconds(torrent).SetBypassIfHighestQuality(highest).SetBypassIfAboveScore(above).
			SetBypassMinScore(int(minScore)).SetDdlDelaySeconds(ddl).SetTags(tags).SetSlots(slots).
			SetOrigin(delayprofile.Origin(origin(e))).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		m.changed = true
		if err := m.delayUsersChanged(ctx, row.ID); err != nil {
			return err
		}
	}
	for _, row := range existing {
		used, err := tx.Catalog.DelaySlot.Query().Where(delayslot.DelayProfileID(row.ID)).Exist(ctx)
		if err != nil {
			return err
		}
		if used {
			continue // a slot still uses it; the pull detaches such entities
		}
		// The quality profiles that reference it lose it.
		if err := m.delayUsersChanged(ctx, row.ID); err != nil {
			return err
		}
		if err := tx.Catalog.QualityProfile.Update().Where(qualityprofile.DelayProfileID(row.ID)).ClearDelayProfileID().Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.DelayProfile.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		m.changed = true
	}
	return nil
}

// delayUsersChanged marks the quality profiles that reference a delay
// profile row (PRF-087).
func (m *materialiser) delayUsersChanged(ctx context.Context, id int64) error {
	ids, err := m.tx.Catalog.QualityProfile.Query().Where(qualityprofile.DelayProfileID(id)).IDs(ctx)
	if err != nil {
		return err
	}
	for _, profile := range ids {
		m.changedProfiles[profile] = true
	}
	return nil
}

func (e *pcdEffective) protocol() string {
	v, _ := e.get("protocol")
	p, _ := v.(map[string]any)
	s, _ := p["preferred_protocol"].(string)
	return s
}

// pcdProfileKinds are the media kinds a PCD quality profile materialises
// for: its items are video qualities, and the video family serves movies
// and TV (PRF-085). Score rows apply per domain (PRF-082).
var pcdProfileKinds = []qualityprofile.MediaKind{qualityprofile.MediaKindMovie, qualityprofile.MediaKindTv}

type profileRowKey struct {
	entity int64
	kind   qualityprofile.MediaKind
}

// profiles reconciles quality profiles and their scores: one row per PCD
// profile and media kind, under the same qualified name.
func (m *materialiser) profiles(ctx context.Context) error {
	tx := m.tx
	rows, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	existing := map[profileRowKey]*ent.QualityProfile{}
	for _, row := range rows {
		existing[profileRowKey{*row.PcdEntityID, row.MediaKind}] = row
	}
	updated := map[int64]bool{} // rows written here, with their version moved
	delayRows, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	m.delayRows = map[int64]int64{}
	for _, row := range delayRows {
		if m.live[*row.PcdEntityID] != nil {
			m.delayRows[*row.PcdEntityID] = row.ID
		}
	}
	for _, e := range m.of(pcdentity.KindQualityProfile) {
		items, cutoff, ok := m.items(e)
		if ok {
			if detail := checkProfileItems(items, cutoff); detail != "" {
				e.problem("profile_invalid", "items", "%s", detail)
				ok = false
			}
		}
		for _, kind := range pcdProfileKinds {
			key := profileRowKey{e.row.ID, kind}
			row := existing[key]
			delete(existing, key)
			if !ok {
				continue // the last valid rows, if any, stay in effect
			}
			if err := m.profile(ctx, e, kind, row, items, cutoff, updated); err != nil {
				return err
			}
		}
	}
	for _, row := range existing {
		used, err := profileBound(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		if used {
			continue // a slot still uses it; the pull detaches such entities
		}
		if err := tx.Catalog.QualityProfile.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		delete(m.changedProfiles, row.ID)
		m.changed = true
	}
	// Local profiles that score a changed format, or scored a removed one
	// (formats), change too.
	if len(m.changedFormats) > 0 {
		scored, err := tx.Catalog.ProfileScore.Query().Where(profilescore.CustomFormatIDIn(slices.Collect(maps.Keys(m.changedFormats))...),
			profilescore.HasQualityProfileWith(qualityprofile.PcdEntityIDIsNil())).All(ctx)
		if err != nil {
			return err
		}
		for _, s := range scored {
			m.changedProfiles[s.QualityProfileID] = true
		}
	}
	var bump []int64
	for id := range m.changedProfiles {
		if !updated[id] {
			bump = append(bump, id)
		}
	}
	if len(bump) > 0 {
		if err := tx.Catalog.QualityProfile.Update().Where(qualityprofile.IDIn(bump...)).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// profile reconciles the row of one PCD profile for one media kind.
func (m *materialiser) profile(ctx context.Context, e *pcdEffective, kind qualityprofile.MediaKind, row *ent.QualityProfile,
	items []model.QualityProfileItem, cutoff string, updated map[int64]bool,
) error {
	tx := m.tx
	name := m.name(e)
	scores := m.scores(e)
	language := e.str("language")
	if language == "any" {
		language = ""
	}
	increment := max(e.num("upgrade_score_increment", 1), 1)
	delay := m.delayProfileRow(e)
	desired := struct {
		UpgradesAllowed                   bool
		MinFormatScore, UpgradeUntilScore int
	}{e.flag("upgrades_allowed"), e.num("min_cf_score", 0), e.num("upgrade_until_score", 0)}
	if row == nil {
		if taken, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.Name(name), qualityprofile.MediaKindEQ(kind)).Exist(ctx); err != nil {
			return err
		} else if taken {
			e.problem("name_taken", "name", "another %s quality profile is named %q, so this one is not in effect for %s", kind, name, kind)
			return nil
		}
		row, err := tx.Catalog.QualityProfile.Create().SetName(name).SetDescription(e.str("description")).
			SetMediaKind(kind).SetOrigin(qualityprofile.Origin(origin(e))).SetPcdEntityID(e.row.ID).
			SetItems(items).SetCutoff(cutoff).SetUpgradesAllowed(desired.UpgradesAllowed).SetMinCfScore(desired.MinFormatScore).
			SetUpgradeUntilScore(desired.UpgradeUntilScore).SetUpgradeScoreIncrement(increment).SetLanguage(language).SetNillableDelayProfileID(delay).Save(ctx)
		if err != nil {
			return err
		}
		if err := m.writeScores(ctx, row.ID, scores); err != nil {
			return err
		}
		m.changedProfiles[row.ID], updated[row.ID], m.changed = true, true, true
		return nil
	}
	stored, err := tx.Catalog.ProfileScore.Query().Where(profilescore.QualityProfileID(row.ID)).All(ctx)
	if err != nil {
		return err
	}
	itemsA, _ := json.Marshal(row.Items)
	itemsB, _ := json.Marshal(items)
	sameRow := row.Name == name && row.Description == e.str("description") && string(row.Origin) == origin(e) &&
		string(itemsA) == string(itemsB) && row.Cutoff == cutoff && row.UpgradesAllowed == desired.UpgradesAllowed &&
		row.MinCfScore == desired.MinFormatScore && row.UpgradeUntilScore == desired.UpgradeUntilScore &&
		row.UpgradeScoreIncrement == increment && row.Language == language && equalID(row.DelayProfileID, delay)
	sameScores := sameProfileScores(stored, scores)
	scoresFormatChanged := false
	for _, s := range stored {
		if m.changedFormats[s.CustomFormatID] {
			scoresFormatChanged = true
		}
	}
	if sameRow && sameScores && !scoresFormatChanged && !m.changedProfiles[row.ID] {
		return nil
	}
	if !sameRow && row.Name != name {
		if taken, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.Name(name), qualityprofile.MediaKindEQ(kind),
			qualityprofile.IDNEQ(row.ID)).Exist(ctx); err != nil {
			return err
		} else if taken {
			e.problem("name_taken", "name", "another %s quality profile is named %q; the previous name stays", kind, name)
			name = row.Name
		}
	}
	// A changed custom format the profile scores changes its effective
	// behaviour, so its version moves too (PRF-087).
	update := tx.Catalog.QualityProfile.UpdateOne(row).SetName(name).SetDescription(e.str("description")).
		SetOrigin(qualityprofile.Origin(origin(e))).SetItems(items).SetCutoff(cutoff).SetUpgradesAllowed(desired.UpgradesAllowed).
		SetMinCfScore(desired.MinFormatScore).SetUpgradeUntilScore(desired.UpgradeUntilScore).
		SetUpgradeScoreIncrement(increment).SetLanguage(language).AddVersion(1)
	if delay == nil {
		update.ClearDelayProfileID()
	} else {
		update.SetDelayProfileID(*delay)
	}
	if err := update.Exec(ctx); err != nil {
		return err
	}
	if !sameScores {
		if _, err := tx.Catalog.ProfileScore.Delete().Where(profilescore.QualityProfileID(row.ID)).Exec(ctx); err != nil {
			return err
		}
		if err := m.writeScores(ctx, row.ID, scores); err != nil {
			return err
		}
	}
	m.changedProfiles[row.ID], updated[row.ID], m.changed = true, true, true
	return nil
}

func equalID(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// checkProfileItems applies the item rules evaluate.Validate enforces
// (EVL-052), which the store cannot import: unique item names and
// qualities, an allowed item, and an allowed cutoff item. Item qualities are
// already known ones.
func checkProfileItems(items []model.QualityProfileItem, cutoff string) string {
	names, qualities := map[string]bool{}, map[string]bool{}
	allowed, cutoffOK := false, false
	for _, item := range items {
		if names[item.Name] {
			return fmt.Sprintf("item %q appears twice", item.Name)
		}
		names[item.Name] = true
		if len(item.Qualities) > 1 && pcdcodec.Quality(item.Name) {
			return fmt.Sprintf("group %q is named like a quality", item.Name)
		}
		for _, q := range item.Qualities {
			if qualities[q] {
				return fmt.Sprintf("quality %q appears twice", q)
			}
			qualities[q] = true
		}
		allowed = allowed || item.Allowed
		if item.Name == cutoff && item.Allowed {
			cutoffOK = true
		}
	}
	switch {
	case !allowed:
		return "no quality is allowed"
	case !cutoffOK:
		return fmt.Sprintf("the cutoff %q is not an allowed item", cutoff)
	}
	return ""
}

// items converts PCD items (best first) into profile items (worst first).
// Unknown and kindless qualities (HDTV-480p) are dropped (inert, PRF-025);
// the cutoff is the item PCD marks upgrade_until.
func (m *materialiser) items(e *pcdEffective) ([]model.QualityProfileItem, string, bool) {
	raw, _ := e.get("items")
	list, _ := raw.([]any)
	var items []model.QualityProfileItem
	cutoff, lostCutoff := "", false
	for _, entry := range list {
		item, _ := entry.(map[string]any)
		enabled, _ := item["enabled"].(bool)
		var out model.QualityProfileItem
		if q, ok := item["quality"].(string); ok {
			if pcdcodec.Quality(q) {
				out = model.QualityProfileItem{Name: q, Qualities: []string{q}, Allowed: enabled}
			}
		} else if group, ok := item["group"].(map[string]any); ok {
			out.Name, _ = group["name"].(string)
			members, _ := group["members"].([]any)
			for _, member := range members {
				if q, ok := member.(string); ok && pcdcodec.Quality(q) {
					out.Qualities = append(out.Qualities, q)
				}
			}
			out.Allowed = enabled
		}
		isCutoff, _ := item["cutoff"].(bool)
		if out.Name == "" || len(out.Qualities) == 0 {
			if isCutoff && cutoff == "" && !lostCutoff {
				// The upgrade_until item has no quality a release can have
				// (for example HDTV-480p alone): every better item meets
				// it, so the nearest better allowed item is the cutoff.
				lostCutoff = true
				for i := len(items) - 1; i >= 0; i-- {
					if items[i].Allowed {
						cutoff = items[i].Name
						break
					}
				}
				e.problem("cutoff_moved", "items", "the upgrade until item has no usable quality; %q is used", cutoff)
			}
			continue
		}
		if isCutoff && cutoff == "" && !lostCutoff {
			cutoff = out.Name
		}
		items = append(items, out)
	}
	slices.Reverse(items)
	if len(items) == 0 {
		e.problem("profile_invalid", "items", "the profile has no known quality, so it is not in effect")
		return nil, "", false
	}
	if cutoff == "" {
		// Without an upgrade_until item, the best allowed item is the cutoff.
		for i := len(items) - 1; i >= 0; i-- {
			if items[i].Allowed {
				cutoff = items[i].Name
				break
			}
		}
		if !lostCutoff {
			e.problem("cutoff_missing", "items", "no item is marked upgrade until; the best allowed item is used")
		}
	}
	return items, cutoff, true
}

// scores lists a profile's effective scores on materialised formats.
func (m *materialiser) scores(e *pcdEffective) []pcdScore {
	var out []pcdScore
	for path, v := range e.effective {
		p, err := merge.ParsePath(merge.AggregateQualityProfile, path)
		if err != nil || p.Field != "scores" || v.IsAbsent() {
			continue
		}
		entityID, err := strconv.ParseInt(p.Key, 10, 64)
		if err != nil {
			continue
		}
		format, ok := m.formatRows[entityID]
		if !ok {
			continue // PRF-052: a reference outside this database's live formats is inert
		}
		var score float64
		if json.Unmarshal(v.JSON(), &score) != nil {
			continue
		}
		out = append(out, pcdScore{format: format, domain: string(p.Domain), score: int(score)})
	}
	slices.SortFunc(out, func(a, b pcdScore) int {
		return cmp.Or(cmp.Compare(a.format, b.format), cmp.Compare(a.domain, b.domain))
	})
	return out
}

func (m *materialiser) writeScores(ctx context.Context, profileID int64, scores []pcdScore) error {
	if len(scores) == 0 {
		return nil
	}
	creates := make([]*ent.ProfileScoreCreate, 0, len(scores))
	for _, s := range scores {
		creates = append(creates, m.tx.Catalog.ProfileScore.Create().SetQualityProfileID(profileID).SetCustomFormatID(s.format).
			SetDomain(s.domain).SetScore(s.score))
	}
	return m.tx.Catalog.ProfileScore.CreateBulk(creates...).Exec(ctx)
}

func sameProfileScores(stored []*ent.ProfileScore, want []pcdScore) bool {
	if len(stored) != len(want) {
		return false
	}
	have := make(map[pcdScore]bool, len(stored))
	for _, s := range stored {
		have[pcdScore{format: s.CustomFormatID, domain: s.Domain, score: s.Score}] = true
	}
	for _, w := range want {
		if !have[w] {
			return false
		}
	}
	return true
}

// storeProblems replaces the materialiser's problems on each live entity.
func (m *materialiser) storeProblems(ctx context.Context) error {
	for _, e := range m.live {
		var kept []model.PcdProblem
		for _, p := range e.row.Problems {
			if !strings.HasPrefix(p.Code, pcdMaterialiseProblem) {
				kept = append(kept, p)
			}
		}
		next := append(kept, e.problems...)
		a, _ := json.Marshal(e.row.Problems)
		b, _ := json.Marshal(next)
		if len(e.row.Problems) == 0 && len(next) == 0 || string(a) == string(b) {
			continue
		}
		if err := m.tx.Catalog.PcdEntity.UpdateOneID(e.row.ID).SetProblems(next).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// delayProfileRow is the row of the delay profile a quality profile names,
// or nil (PRF-052: a reference to nothing in effect is inert).
func (m *materialiser) delayProfileRow(e *pcdEffective) *int64 {
	v, _ := e.get("delay_profile")
	id, ok := v.(float64)
	if !ok {
		return nil
	}
	row, ok := m.delayRows[int64(id)]
	if !ok {
		return nil
	}
	return &row
}

// delayBound reports whether a bound quality profile uses a delay profile
// entity. It reads the profile's effective doc, not only its row: a pull
// that unlinks the two has not rewritten the row yet.
func (repo *Repository) delayBound(ctx context.Context, tx *store.Tx, entityID int64) (bool, error) {
	rows, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityID(entityID)).IDs(ctx)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	users, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.DelayProfileIDIn(rows...)).All(ctx)
	if err != nil {
		return false, err
	}
	for _, user := range users {
		bound, err := profileBound(ctx, tx, user.ID)
		if err != nil {
			return false, err
		}
		if !bound || user.PcdEntityID == nil {
			continue
		}
		state, err := repo.LoadPcdEntity(ctx, tx, *user.PcdEntityID)
		if err != nil {
			return false, err
		}
		doc, ok, err := EffectivePcdDoc(state)
		if err != nil {
			return false, err
		}
		if ok && docReferences(doc, entityID) {
			return true, nil
		}
	}
	return false, nil
}

// pcdReferenced reports whether an entity's materialised rows are in use
// outside the database: a slot binds its profile or delay profile, a bound
// profile uses its delay profile, or a local profile scores its custom format (PRF-046, PRF-047).
func (repo *Repository) pcdReferenced(ctx context.Context, tx *store.Tx, row *ent.PcdEntity) (bool, error) {
	switch row.Kind {
	case pcdentity.KindQualityProfile:
		ids, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(row.ID)).IDs(ctx)
		if err != nil || len(ids) == 0 {
			return false, err
		}
		return profileBound(ctx, tx, ids[0])
	case pcdentity.KindDelayProfile:
		used, err := tx.Catalog.DelaySlot.Query().Where(delayslot.HasDelayProfileWith(delayprofile.PcdEntityID(row.ID))).Exist(ctx)
		if err != nil || used {
			return used, err
		}
		return repo.delayBound(ctx, tx, row.ID)
	case pcdentity.KindCustomFormat:
		return tx.Catalog.ProfileScore.Query().Where(profilescore.HasCustomFormatWith(customformat.PcdEntityID(row.ID)),
			profilescore.HasQualityProfileWith(qualityprofile.PcdEntityIDIsNil())).Exist(ctx)
	}
	return false, nil
}

// profileBound reports whether a movie slot link or a TitleSlot binds a
// quality profile row (PRF-084, PRF-086).
func profileBound(ctx context.Context, tx *store.Tx, id int64) (bool, error) {
	if bound, err := tx.Catalog.SlotProfile.Query().Where(slotprofile.QualityProfileID(id)).Exist(ctx); err != nil || bound {
		return bound, err
	}
	return tx.Catalog.TitleSlot.Query().Where(titleslot.QualityProfileID(id)).Exist(ctx)
}

// materialiseAfterWrite reconciles a database after a user write changed
// one of its entities.
func (repo *Repository) materialiseAfterWrite(ctx context.Context, tx *store.Tx, databaseID int64, result PcdWriteResult) error {
	if !result.Changed {
		return nil
	}
	_, err := repo.MaterialisePcd(ctx, tx, databaseID)
	return err
}
