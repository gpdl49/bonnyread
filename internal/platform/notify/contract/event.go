// Package contract contains the notification payload and subscription types.
package contract

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const Version = "bonnyread.event/1"

const (
	Grabbed           = "download.grabbed"
	DownloadFailed    = "download.failed"
	ManualInteraction = "download.manual_interaction_required"
	Attention         = "download.attention"
	FileImported      = "file.imported"
	FileUpgraded      = "file.upgraded"
	FileDeleted       = "file.deleted"
	// The import outcome and library file events of 06-import.md IMP-095.
	ImportCompleted  = "import.completed"
	ImportRejected   = "import.rejected"
	FileRenamed      = "file.renamed"
	ExtraWritten     = "extra.written"
	ExtraDeleted     = "extra.deleted"
	ExtractionFailed = "download.extraction_failed"
	// ProcessingRequested and ProcessingTimedOut are the external processing
	// hold events (05-downloads DLD-078, DLD-080, DLD-122).
	ProcessingRequested = "download.processing_requested"
	ProcessingTimedOut  = "download.processing_timed_out"
	IRCDisconnected     = "irc.disconnected"
	SubtitleDownloaded  = "subtitle.downloaded"
	DownloadImported    = "download.imported"
	HealthFailed        = "health.failed"
	HealthRestored      = "health.restored"
	JobFailed           = "job.failed"
	PluginDisabled      = "plugin.disabled"
	Test                = "notification.test"

	ProfileUpdateBlocked   = "profile.update_blocked"
	ProfilePublishFailed   = "profile.publish_failed"
	ProfileConflictPending = "profile.conflict_pending"

	RequestFulfilmentFailed = "request.fulfilment_failed"
	RequestCreated          = "request.created"
	RequestAvailable        = "request.available"
	RequestApproved         = "request.approved"
	RequestDeclined         = "request.declined"
	RequestWithdrawn        = "request.withdrawn"

	IssueCreated   = "issue.created"
	IssueCommented = "issue.commented"
	IssueResolved  = "issue.resolved"
	IssueReopened  = "issue.reopened"
)

// File deletion reasons of file.deleted (IMP-095, DOM-085).
const (
	FileDeletedUpgrade        = "upgrade"
	FileDeletedMissing        = "missing_from_disk"
	FileDeletedUserDelete     = "user_delete"
	FileDeletedManualOverride = "manual_override"
	FileDeletedItemDeleted    = "item_deleted"
	FileDeletedSlotRemoved    = "slot_removed"
)

type EventType struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	DataSchema  string `json:"dataSchema"`
	Permission  string `json:"-"`
	Admin       bool   `json:"-"`
}

var Types = []EventType{
	{Grabbed, "A release was grabbed.", "NotificationDownloadData", "activity:read", false},
	{DownloadFailed, "A download failed.", "NotificationDownloadData", "activity:read", false},
	{ManualInteraction, "A download needs manual intervention.", "NotificationDownloadData", "activity:read", false},
	{Attention, "A download policy condition needs attention.", "NotificationDownloadData", "activity:read", false},
	{FileImported, "A media file was imported.", "NotificationImportData", "library:read", false},
	{DownloadImported, "A download was imported.", "NotificationDownloadData", "activity:read", false},
	{FileUpgraded, "A media file replaced the files it upgraded.", "NotificationFileUpgradedData", "library:read", false},
	{FileDeleted, "A media file was removed from the library.", "NotificationFileDeletedData", "library:read", false},
	{ImportCompleted, "An import finished: imported, not an upgrade, or failed.", "NotificationImportCompletedData", "activity:read", false},
	{ImportRejected, "An import was refused.", "NotificationImportRejectedData", "activity:read", false},
	{FileRenamed, "A media file was renamed or moved in its root folder.", "NotificationFileRenamedData", "library:read", false},
	{ExtraWritten, "Bonnyread wrote a sidecar file next to a media file.", "NotificationExtraData", "library:read", false},
	{ExtraDeleted, "A sidecar file of a media file was removed.", "NotificationExtraData", "library:read", false},
	{ExtractionFailed, "Extracting a completed download failed.", "NotificationDownloadData", "activity:read", false},
	{ProcessingRequested, "A completed download is held for an external processing tool.", "NotificationProcessingData", "activity:read", false},
	{ProcessingTimedOut, "An external processing hold passed its deadline.", "NotificationProcessingData", "activity:read", false},
	{IRCDisconnected, "An IRC announce network lost its connection.", "NotificationIRCData", "indexer:read", true},
	{SubtitleDownloaded, "A subtitle was downloaded for a media file.", "NotificationSubtitleData", "library:read", false},
	{HealthFailed, "A health issue opened or changed severity.", "NotificationHealthData", "system:read:health", true},
	{HealthRestored, "A health issue resolved.", "NotificationHealthData", "system:read:health", true},
	{JobFailed, "A workflow job exhausted its attempts.", "NotificationJobData", "system:read:jobs", true},
	{PluginDisabled, "A plug-in was disabled after repeated failures.", "NotificationPluginData", "system:read:health", true},
	{ProfileUpdateBlocked, "A profile database update is blocked; the previous version stays in effect.", "NotificationProfileData", "profile:read", false},
	{ProfilePublishFailed, "Publishing profile drafts failed, or its outcome is unknown.", "NotificationProfileData", "profile:read", false},
	{ProfileConflictPending, "A profile database pull left local changes in conflict.", "NotificationProfileData", "profile:read", false},
}

// staged types belong to the request and issue contracts. The server lists them
// with Types through internal/api/requestadapter (app.StagedNotificationBackend);
// a catalog without the request contract omits them.
var staged = []EventType{
	{RequestFulfilmentFailed, "An approved request cannot be fulfilled until someone acts.", "NotificationRequestFulfilmentData", "request:read", false},
	{RequestCreated, "A request is waiting for approval.", "NotificationRequestData", "request:read", false},
	{RequestApproved, "A request was approved, by a person or automatically.", "NotificationRequestData", "request:read", false},
	{RequestAvailable, "A request is complete. Only the requester’s own connections can receive it.", "NotificationRequestAvailabilityData", "request:read", false},
	{RequestDeclined, "A request was declined.", "NotificationRequestData", "request:read", false},
	{RequestWithdrawn, "A request was withdrawn.", "NotificationRequestData", "request:read", false},
	{IssueCreated, "A problem with a library title was reported.", "NotificationIssueData", "issue:read", false},
	{IssueCommented, "Someone commented on an issue.", "NotificationIssueData", "issue:read", false},
	{IssueResolved, "An issue was resolved.", "NotificationIssueData", "issue:read", false},
	{IssueReopened, "An issue was reopened.", "NotificationIssueData", "issue:read", false},
}

// StagedTypes lists the request contract's types, which the server adds to the
// catalog.
func StagedTypes() []EventType { return slices.Clone(staged) }

func Lookup(kind string) (EventType, bool) {
	for _, types := range [][]EventType{Types, staged} {
		for _, eventType := range types {
			if eventType.ID == kind {
				return eventType, true
			}
		}
	}
	return EventType{}, false
}

type RequestAvailabilityData struct {
	RequestID string `json:"requestId"`
	SlotID    string `json:"slotId"`
	Status    string `json:"status"`
}

type Instance struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type Actor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type Subject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Slot string `json:"slot,omitempty"`
}

type Envelope struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Time        time.Time       `json:"time"`
	Instance    Instance        `json:"instance"`
	Actor       Actor           `json:"actor"`
	Subject     Subject         `json:"subject"`
	Data        json.RawMessage `json:"data"`
}

// Source also contains routing information that does not go over the wire.
type Source struct {
	Actor          Actor           `json:"actor"`
	Subject        Subject         `json:"subject"`
	Data           json.RawMessage `json:"data"`
	OwnerID        string          `json:"ownerId,omitempty"`
	Tags           []string        `json:"tags,omitempty"`
	Severity       string          `json:"severity,omitempty"`
	SuppressTarget string          `json:"suppressTarget,omitempty"`
	RefreshOnly    bool            `json:"refreshOnly,omitempty"`
}

var crockford = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

func NewEnvelope(kind string, instance Instance, source Source, now time.Time) Envelope {
	var raw [16]byte
	ms := now.UnixMilli()
	for i := 5; i >= 0; i-- {
		raw[i] = byte(ms)
		ms >>= 8
	}
	rand.Read(raw[6:])
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	id := string([]byte{alphabet[raw[0]>>5], alphabet[raw[0]&31]}) + crockford.EncodeToString(raw[1:])
	return Envelope{Version, id, kind, now.UTC(), instance, source.Actor, source.Subject, source.Data}
}

type Filter struct {
	MediaKinds  []string `json:"mediaKinds,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Slots       []string `json:"slots,omitempty"`
	MinSeverity string   `json:"minSeverity,omitempty"`
	OwnOnly     bool     `json:"ownOnly,omitempty"`
}

func SeverityRank(value string) int {
	switch value {
	case "info":
		return 1
	case "warning":
		return 2
	case "error":
		return 3
	default:
		return 0
	}
}

// MatchPattern accepts exact IDs, a dotted namespace followed by .* and *.
// job.failed is opt-in and must be selected by its exact ID.
func MatchPattern(pattern, kind string) bool {
	if pattern == kind {
		return true
	}
	if kind == JobFailed {
		return false
	}
	prefix, wildcard := strings.CutSuffix(pattern, ".*")
	return pattern == "*" || (wildcard && strings.HasPrefix(kind, prefix+"."))
}

func (f Filter) Matches(s Source, owner string) bool {
	return (len(f.MediaKinds) == 0 || slices.Contains(f.MediaKinds, s.Subject.Kind)) &&
		(len(f.Tags) == 0 || slices.ContainsFunc(f.Tags, func(tag string) bool { return slices.Contains(s.Tags, tag) })) &&
		(len(f.Slots) == 0 || slices.Contains(f.Slots, s.Subject.Slot)) &&
		SeverityRank(s.Severity) >= SeverityRank(f.MinSeverity) &&
		(!f.OwnOnly || (owner != "" && owner == s.OwnerID))
}

// Email holds the non-secret SMTP settings of an email target. The SMTP
// username and password are separate write-only columns.
type Email struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Security string   `json:"security"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	ReplyTo  string   `json:"replyTo,omitempty"`
}

// Message holds the non-secret options of the chat and push drivers.
// Priority uses the receiving service's own scale; tags are ntfy tags or
// Apprise tags.
type Message struct {
	Priority *int     `json:"priority,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	// PathMappings rewrite Bonnyread paths to the media server's paths for a
	// library refresh (IMP-078). The longest matching From prefix wins.
	PathMappings []PathMapping `json:"pathMappings,omitempty"`
}

// PathMapping rewrites one absolute path prefix.
type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// RefreshPath is one changed file or folder of a media-server refresh: its absolute
// Bonnyread path and whether it was deleted.
type RefreshPath struct {
	Path    string `json:"path"`
	Deleted bool   `json:"deleted,omitempty"`
	Folder  bool   `json:"folder,omitempty"`
}

// SMTP connection security. Plaintext is accepted only for a loopback host.
const (
	SecurityImplicitTLS = "implicit_tls"
	SecuritySTARTTLS    = "starttls"
	SecurityNone        = "none"
)

// Template is a logic-less Mustache template for one event type. An empty
// HTML body sends a plain-text message only.
type Template struct {
	EventType string `json:"eventType"`
	Subject   string `json:"subject"`
	Text      string `json:"text"`
	HTML      string `json:"html,omitempty"`
}
