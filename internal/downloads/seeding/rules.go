package seeding

import (
	"slices"
	"sort"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Seeding rules (DLD-097, DLD-098, DLD-101): the first enabled rule by
// priority whose scope matches a seeding Download decides when the manager
// stops or removes it.

// Unlinked modes (DLD-097).
const (
	UnlinkedProvenance = "provenance"
	UnlinkedHardlink   = "hardlink"
)

// When-unlinked behaviours.
const (
	WhenUnlinkedKeep                  = "keep"
	WhenUnlinkedRemoveNow             = "remove_now"
	WhenUnlinkedRemoveAfterObligation = "remove_after_obligation"
)

// Actions.
const (
	ActionStop       = "stop"
	ActionRemove     = "remove"
	ActionRemoveData = "remove_data"
)

// Privacy scope values.
const (
	PrivacyAny     = "any"
	PrivacyPrivate = "private"
	PrivacyPublic  = "public"
)

// DefaultUnregisteredAfter is rule.unregistered_after_seconds when a rule
// sets none (DLD-101).
const DefaultUnregisteredAfter int64 = 3600

// Scope limits the Downloads a rule applies to. An empty list matches all.
type Scope struct {
	IndexerIDs []string `json:"indexerIds,omitempty"`
	Privacy    string   `json:"privacy,omitempty"`
	MediaKinds []string `json:"mediaKinds,omitempty"`
	ClientIDs  []string `json:"clientIds,omitempty"`
	// Phases are imported, failed or racing.
	Phases []string `json:"phases,omitempty"`
}

// Rule is one seeding rule.
type Rule struct {
	ID       string
	Name     string
	Enabled  bool
	Priority int
	Scope    Scope

	MaxRatio           *float64
	MinSeedSeconds     int64
	MaxSeedSeconds     *int64
	MaxInactiveSeconds *int64
	UnlinkedMode       string
	WhenUnlinked       string
	MinSeeders         *int64
	// UnregisteredAfter is in seconds; zero means the default.
	UnregisteredAfter int64
	Action            string
}

// Default is the rule that applies when none matches: it acts as soon as the
// obligation is met, with the client's removal setting.
func Default(action string) Rule {
	zero := 0.0
	if !ValidAction(action) {
		action = ActionRemove
	}
	return Rule{ID: "default", Name: "Default", Enabled: true, MaxRatio: &zero, UnlinkedMode: UnlinkedProvenance,
		WhenUnlinked: WhenUnlinkedKeep, UnregisteredAfter: DefaultUnregisteredAfter, Action: action}
}

func ValidAction(action string) bool {
	return action == ActionStop || action == ActionRemove || action == ActionRemoveData
}

func ValidUnlinkedMode(mode string) bool {
	return mode == UnlinkedProvenance || mode == UnlinkedHardlink
}

func ValidWhenUnlinked(when string) bool {
	return when == WhenUnlinkedKeep || when == WhenUnlinkedRemoveNow || when == WhenUnlinkedRemoveAfterObligation
}

// Subject is what scope matching knows about a Download.
type Subject struct {
	IndexerID string
	Private   *bool
	MediaKind string
	ClientID  string
	Phase     string
}

// Matches reports whether the scope covers the subject. A privacy scope
// needs a known privacy.
func (s Scope) Matches(subject Subject) bool {
	if len(s.IndexerIDs) > 0 && !slices.Contains(s.IndexerIDs, subject.IndexerID) {
		return false
	}
	if len(s.MediaKinds) > 0 && !slices.Contains(s.MediaKinds, subject.MediaKind) {
		return false
	}
	if len(s.ClientIDs) > 0 && !slices.Contains(s.ClientIDs, subject.ClientID) {
		return false
	}
	if len(s.Phases) > 0 && !slices.Contains(s.Phases, subject.Phase) {
		return false
	}
	switch s.Privacy {
	case PrivacyPrivate:
		return subject.Private != nil && *subject.Private
	case PrivacyPublic:
		return subject.Private != nil && !*subject.Private
	}
	return true
}

// Select returns the first enabled rule by priority (then list order) whose
// scope matches, else fallback.
func Select(rules []Rule, subject Subject, fallback Rule) Rule {
	ordered := slices.Clone(rules)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Priority < ordered[j].Priority })
	for _, rule := range ordered {
		if rule.Enabled && rule.Scope.Matches(subject) {
			return rule
		}
	}
	return fallback
}

// State is one evaluation's view of a seeding Download.
type State struct {
	Obligation          model.SeedObligation
	Private             bool
	Ratio               float64
	SeedingSeconds      int64
	InactiveSeconds     int64 // -1 when unknown
	UnregisteredSeconds int64
	Seeders             int64 // -1 when unknown
	// Unlinked is the rule's unlinked_mode verdict (DLD-097).
	Unlinked bool
}

// Verdict reasons.
const (
	ReasonRatio        = "seed_ratio"
	ReasonSeedTime     = "seed_time"
	ReasonInactive     = "seed_inactive"
	ReasonUnlinked     = "unlinked"
	ReasonUnregistered = "tracker_unregistered"
)

// Verdict is what the manager does now.
type Verdict struct {
	Act    bool
	Action string
	Reason string
}

// Evaluate applies DLD-098 and DLD-101 to one Download.
func Evaluate(rule Rule, s State) Verdict {
	after := rule.UnregisteredAfter
	if after <= 0 {
		after = DefaultUnregisteredAfter
	}
	if s.UnregisteredSeconds >= after {
		// The tracker voided the obligation (DLD-101): linked payloads keep
		// their data; unlinked ones lose it only when the rule removes data.
		action := ActionRemove
		if s.Unlinked && rule.Action == ActionRemoveData {
			action = ActionRemoveData
		}
		return Verdict{Act: true, Action: action, Reason: ReasonUnregistered}
	}
	if rule.MinSeeders != nil && s.Seeders >= 0 && s.Seeders < *rule.MinSeeders {
		return Verdict{}
	}
	met := Met(s.Obligation, s.Ratio, s.SeedingSeconds)
	unlinked := s.Unlinked && (rule.WhenUnlinked == WhenUnlinkedRemoveNow || rule.WhenUnlinked == WhenUnlinkedRemoveAfterObligation)
	if !met && !(unlinked && rule.WhenUnlinked == WhenUnlinkedRemoveNow && !s.Private) {
		// A private torrent is never removed before its obligation; a public
		// one may be when its payload left the library and the rule says so.
		return Verdict{}
	}
	action := rule.Action
	if !ValidAction(action) {
		action = ActionRemove
	}
	switch {
	case rule.MaxRatio != nil && s.Ratio >= *rule.MaxRatio && s.SeedingSeconds >= rule.MinSeedSeconds:
		return Verdict{Act: true, Action: action, Reason: ReasonRatio}
	case rule.MaxSeedSeconds != nil && s.SeedingSeconds >= *rule.MaxSeedSeconds:
		return Verdict{Act: true, Action: action, Reason: ReasonSeedTime}
	case rule.MaxInactiveSeconds != nil && s.InactiveSeconds >= 0 && s.InactiveSeconds >= *rule.MaxInactiveSeconds:
		return Verdict{Act: true, Action: action, Reason: ReasonInactive}
	case unlinked:
		return Verdict{Act: true, Action: action, Reason: ReasonUnlinked}
	}
	return Verdict{}
}
