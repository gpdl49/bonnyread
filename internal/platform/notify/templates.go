package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cbroglie/mustache"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
)

// Templates are logic-less Mustache (OPN-136, D26). A template sees one
// context built from the event envelope: event, instance, actor, subject and
// the whitelisted data fields of its event type. Values are plain maps, lists,
// strings, numbers and booleans, so a template cannot call methods, read
// partials from disk or reach anything else in the process.

const (
	maxSubjectBytes  = 1 << 10
	maxTextBytes     = 32 << 10
	maxHTMLBytes     = 64 << 10
	maxRenderedBytes = 1 << 20
	// A Q-encoded subject can be about 3.5 times its UTF-8 length.
	maxRenderedSubject = 250
)

// Template error codes are stable API values (problem `template_invalid`).
const (
	TemplateSyntax          = "syntax"
	TemplateUnknownVariable = "unknown_variable"
	TemplateNotScalar       = "not_scalar"
	TemplatePartial         = "partial_not_allowed"
	TemplateTooLarge        = "too_large"
	TemplateRequired        = "required"
	TemplateEncoding        = "invalid_utf8"
	TemplateEventType       = "unknown_event_type"
	TemplateDuplicate       = "duplicate_event_type"
)

// TemplateError reports one problem in one part of a template.
type TemplateError struct {
	EventType string
	Part      string // subject, text or html
	Code      string
	Message   string
}

func (e TemplateError) Error() string { return e.Message }

// Variable documents one template variable. Names are dotted paths from the
// root; list items are written as name[].field and are reached inside a
// section over the list.
type Variable struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

type node struct {
	kind        string // string, number, boolean, object, list
	description string
	fields      []field
	item        *node
}

type field struct {
	name string
	node *node
}

func (n *node) child(name string) *node {
	for _, f := range n.fields {
		if f.name == name {
			return f.node
		}
	}
	return nil
}

func str(description string) *node     { return &node{kind: "string", description: description} }
func num(description string) *node     { return &node{kind: "number", description: description} }
func boolean(description string) *node { return &node{kind: "boolean", description: description} }
func obj(description string, fields ...field) *node {
	return &node{kind: "object", description: description, fields: fields}
}
func list(description string, item *node) *node {
	return &node{kind: "list", description: description, item: item}
}
func f(name string, n *node) field { return field{name, n} }

func downloadFields() []field {
	return []field{
		f("downloadId", str("Download ID.")),
		f("releaseTitle", str("Release title as grabbed.")),
		f("targets", list("Items and slots the download feeds.", obj("A target.",
			f("itemId", str("Item ID.")), f("slot", str("Slot name."))))),
		f("actions", list("Manual actions offered for the download.", str("An action ID."))),
	}
}

func packDownloadFields() []field {
	replacement := obj("A replaced file.",
		f("rootId", str("Old root folder ID.")), f("path", str("Old path relative to the root folder.")),
		f("quality", str("Old file quality.")), f("newRootId", str("New root folder ID.")),
		f("newPath", str("New path relative to the root folder.")),
	)
	episode := obj("Episode outcome.",
		f("number", num("Episode number.")), f("result", str("Episode outcome in plain words.")),
		f("reasonCode", str("Typed reason for an episode that was not imported.")),
		f("reasonText", str("Display text for the episode reason.")),
		f("replacements", list("Files replaced for this episode.", replacement)),
	)
	return append(downloadFields(),
		f("reasonCode", str("Typed import-block reason.")),
		f("reasonText", str("Display text for the typed import-block reason.")),
		f("pack", obj("Season pack, when the download covers a pack.",
			f("series", str("Series title.")), f("season", num("Season number.")),
			f("episodes", list("Episodes in the pack.", episode)),
		)),
	)
}

// The data schema follows the payload contract in the OpenAPI document
// (Notification*Data). Fields that backup sanitisation strips are left out:
// a download `reason` is copied from the download detail, which backups
// replace because it can quote upstream URLs and credentials.
var dataSchemas = map[string]*node{
	contract.Grabbed:           obj("Download data.", packDownloadFields()...),
	contract.DownloadFailed:    obj("Download data.", packDownloadFields()...),
	contract.ManualInteraction: obj("Download data.", packDownloadFields()...),
	contract.DownloadImported:  obj("Download data.", packDownloadFields()...),
	contract.Attention: obj("Download data.", append(packDownloadFields(),
		f("condition", str("The download policy condition that holds (DLD-057).")))...),
	contract.FileImported: obj("Import data.", append(packDownloadFields(),
		f("file", obj("The imported media file.",
			f("id", str("Media file ID.")), f("rootId", str("Root folder ID.")),
			f("path", str("Path relative to the root folder.")), f("sizeBytes", num("File size in bytes.")))),
		f("seriesFolder", obj("Series folder changed by a pack import.",
			f("rootId", str("Root folder ID.")), f("path", str("Path relative to the root folder.")))),
		f("source", str("Import source: download or rescan.")), f("sourcePath", str("Path the file was imported from.")),
		f("inode", str("Source inode, when known.")), f("transferMethod", str("How the file was placed.")),
		f("fromScan", boolean("True when a library scan found the file in place; the download fields are then empty.")),
	)...),
	contract.FileUpgraded: obj("Upgrade data.",
		f("file", fileSchema("The new media file.")),
		f("retired", list("Files the new file replaced.", obj("A retired file.",
			f("id", str("Media file ID.")), f("rootId", str("Root folder ID.")),
			f("path", str("Path relative to the root folder.")),
			f("recyclePath", str("Path in the recycle bin, when the file was kept there."))))),
		f("slot", str("Slot name.")), f("itemId", str("Item ID.")), f("downloadId", str("Download ID, when a download was imported.")),
	),
	contract.FileDeleted: obj("Deletion data.",
		f("file", fileSchema("The removed media file.")),
		f("reason", str("upgrade, missing_from_disk, user_delete, manual_override, item_deleted or slot_removed.")),
		f("slot", str("Slot name, when known.")), f("itemId", str("Item ID, when known.")),
	),
	contract.ImportCompleted: obj("Import outcome data.",
		f("downloadId", str("Download ID.")), f("releaseTitle", str("Release title as grabbed.")),
		f("status", str("imported, not_an_upgrade or failed.")),
		f("targets", list("Per-target results.", obj("A target result.",
			f("itemId", str("Item ID.")), f("slot", str("Slot name.")),
			f("result", str("imported, not_wanted, rejected, skipped, superseded or pending.")),
			f("reason", str("Rejection code, when rejected.")), f("mediaFileId", str("Media file ID, when imported.")),
			f("transferMethod", str("How the file was placed, when imported."))))),
		f("overrides", list("Overridable rejection codes the reason policy accepted (05-downloads.md DLD-085).", str("Rejection code."))),
	),
	contract.ImportRejected: obj("Import refusal data.",
		f("downloadId", str("Download ID.")), f("releaseTitle", str("Release title as grabbed.")),
		f("next", str("What the reason policy did: fail, imported, blocked or retry.")),
		f("rejections", list("The rejections.", obj("A rejection.",
			f("code", str("Rejection code (06-import.md IMP-030).")), f("class", str("Reason class (05-downloads.md DLD-084).")),
			f("scope", str("request, unit, file or placement."))))),
		f("targets", list("Items and slots the download feeds.", obj("A target.",
			f("itemId", str("Item ID.")), f("slot", str("Slot name."))))),
	),
	contract.FileRenamed: obj("Rename data.",
		f("file", fileSchema("The renamed media file, at its new path.")),
		f("from", str("Old path relative to the root folder.")), f("to", str("New path relative to the root folder.")),
		f("extrasMoved", num("Sidecar files moved with it.")),
		f("itemId", str("Item ID, when known.")), f("slot", str("Slot name, when known.")),
	),
	contract.ExtraWritten:        extraSchema(),
	contract.ExtraDeleted:        extraSchema(),
	contract.ExtractionFailed:    obj("Download data.", packDownloadFields()...),
	contract.ProcessingRequested: processingSchema(),
	contract.ProcessingTimedOut:  processingSchema(),
	contract.IRCDisconnected: obj("IRC network data.",
		f("networkId", str("IRC network ID.")), f("networkName", str("IRC network name.")),
		f("state", str("Connection state: disconnected or auth_failed.")),
	),
	contract.SubtitleDownloaded: obj("Subtitle data.",
		f("file", fileSchema("The media file the subtitle belongs to.")),
		f("language", str("Subtitle language (ISO 639).")), f("hearingImpaired", boolean("True for a hearing-impaired subtitle.")),
		f("forced", boolean("True for a forced subtitle.")), f("provider", str("Subtitle provider ID.")),
		f("itemId", str("Item ID.")), f("slot", str("Slot name.")),
	),
	contract.HealthFailed:   healthSchema(),
	contract.HealthRestored: healthSchema(),
	contract.JobFailed: obj("Job data.",
		f("jobId", str("Job ID.")), f("action", str("Workflow action.")), f("attempts", num("Attempts made."))),
	contract.PluginDisabled: obj("Plug-in data.",
		f("id", str("Plug-in version ID.")), f("pluginId", str("Plug-in ID.")),
		f("version", str("Plug-in version.")), f("reason", str("Why it was disabled: auto."))),
	contract.ProfileUpdateBlocked:   profileSchema(),
	contract.ProfilePublishFailed:   profileSchema(),
	contract.ProfileConflictPending: profileSchema(),
	contract.RequestFulfilmentFailed: obj("Request fulfilment data.",
		f("requestId", str("Request ID.")), f("state", str("blocked or stopped.")), f("reason", str("Reason code of the request's fulfilment."))),
	contract.RequestCreated: requestSchema(),
	contract.RequestAvailable: obj("Request availability data.",
		f("requestId", str("Request ID.")), f("slotId", str("Slot ID.")), f("status", str("complete."))),
	contract.RequestApproved:  requestSchema(),
	contract.RequestDeclined:  requestSchema(),
	contract.RequestWithdrawn: requestSchema(),
	contract.IssueCreated:     issueSchema(),
	contract.IssueCommented:   issueSchema(),
	contract.IssueResolved:    issueSchema(),
	contract.IssueReopened:    issueSchema(),
	contract.Test:             obj("Empty for a test notification."),
}

func processingSchema() *node {
	return obj("Processing hold data.", append(downloadFields(),
		f("indexerId", str("Indexer of the release, when known.")),
		f("releaseSizeBytes", num("Advertised release size, when known.")),
		f("ruleId", str("The processing rule that holds the download.")),
		f("workingDirectory", str("The bonnyread-owned directory holding the files.")),
		f("deadline", str("When the hold times out (RFC 3339).")),
		f("files", list("The held media files.", obj("A held file.",
			f("path", str("Path relative to the working directory.")), f("size", num("Size in bytes.")),
			f("class", str("File class."))))),
	)...)
}

func extraSchema() *node {
	return obj("Sidecar data.",
		f("extra", obj("The sidecar file.",
			f("id", str("Extra file ID.")), f("rootId", str("Root folder ID.")),
			f("path", str("Path relative to the root folder.")), f("kind", str("Sidecar kind, for example nfo or subtitle.")))),
		f("fileId", str("ID of the media file it belongs to.")),
		f("itemId", str("Item ID, when known.")), f("slot", str("Slot name, when known.")),
	)
}

func fileSchema(description string) *node {
	return obj(description,
		f("id", str("Media file ID.")), f("rootId", str("Root folder ID.")),
		f("path", str("Path relative to the root folder.")), f("sizeBytes", num("File size in bytes.")))
}

func requestSchema() *node {
	return obj("Request data.",
		f("requestId", str("Request ID.")), f("status", str("pending, approved, declined or withdrawn.")),
		f("mediaKind", str("Media kind of the requested target.")), f("slotId", str("Slot ID.")),
		f("autoApproved", boolean("True when the request was approved automatically.")))
}

func issueSchema() *node {
	return obj("Issue data.",
		f("issueId", str("Issue ID.")), f("titleId", str("Title ID.")),
		f("kind", str("video, audio, subtitles or other.")), f("status", str("open or resolved.")),
		f("commentId", str("Comment ID, on issue.commented.")))
}

func profileSchema() *node {
	return obj("Profile database data.",
		f("databaseId", str("Profile database ID.")), f("databaseName", str("Profile database name.")),
		f("commit", str("Upstream commit, when known.")),
		f("reason", str("Why an update is blocked: incompatible or operation_failed.")), f("file", str("Failing op file of a blocked update.")),
		f("stage", str("Publish stage that failed.")), f("outcome", str("Publish outcome: failed, stale or unknown.")),
		f("conflicts", num("Changes newly left in conflict.")),
		f("entityId", str("Entity ID, when every conflict is on one entity.")), f("entityKind", str("Entity kind.")),
		f("entityName", str("Entity name.")))
}

func healthSchema() *node {
	return obj("Health data.",
		f("id", str("Health issue ID.")), f("type", str("health.failed or health.restored.")),
		f("checkId", str("Health check ID.")), f("code", str("Issue code.")),
		f("severity", str("info, warning or error.")), f("subject", str("Affected subject.")))
}

func rootSchema(eventType string) *node {
	data := eventCatalog.definitions[eventType].data
	if data == nil {
		return nil
	}
	return obj("Template context.",
		f("event", obj("The event.",
			f("id", str("Event ID (ULID).")), f("type", str("Event type.")),
			f("time", str("Event time, RFC 3339 UTC.")), f("description", str("Event type description.")),
			f("test", boolean("True for a test send.")))),
		f("instance", obj("This Bonnyread instance.", f("name", str("Instance name.")), f("url", str("Instance URL.")))),
		f("actor", obj("Who caused the event.", f("type", str("user, system or schedule.")), f("id", str("Actor ID.")))),
		f("subject", obj("What the event is about.",
			f("kind", str("Subject kind.")), f("id", str("Subject ID.")), f("slot", str("Slot, when relevant.")))),
		f("data", data),
	)
}

// TemplateEventTypes lists every event type with a default template: the
// notifiable catalog plus the test event.
func TemplateEventTypes() []contract.EventType {
	types := EventTypes(false)
	return append(types, eventCatalog.test)
}

// StagedTemplateEventTypes includes the additional types available to the staged server.
func StagedTemplateEventTypes() []contract.EventType {
	return append(TemplateEventTypes(), eventCatalog.staged...)
}

// TemplateTypeAvailable reports whether a template type is enabled on this API surface.
func TemplateTypeAvailable(eventType string, staged bool) bool {
	entry, ok := eventCatalog.definitions[eventType]
	return ok && (staged || !entry.staged)
}

// Variables documents the template variables of an event type.
func Variables(eventType string) []Variable {
	root := rootSchema(eventType)
	if root == nil {
		return nil
	}
	var out []Variable
	var walk func(prefix string, n *node)
	walk = func(prefix string, n *node) {
		for _, f := range n.fields {
			name := prefix + f.name
			out = append(out, Variable{Name: name, Type: f.node.kind, Description: f.node.description})
			switch f.node.kind {
			case "object":
				walk(name+".", f.node)
			case "list":
				if f.node.item.kind == "object" {
					walk(name+"[].", f.node.item)
				}
			}
		}
	}
	walk("", root)
	return out
}

// ValidateTemplate parses each part and checks every tag against the event
// type's variables. It returns nil when the template is valid.
func ValidateTemplate(t contract.Template) []TemplateError {
	return validateTemplate(t, false)
}

// ValidateStagedTemplate also accepts event types enabled by the staged server.
func ValidateStagedTemplate(t contract.Template) []TemplateError {
	return validateTemplate(t, true)
}

func validateTemplate(t contract.Template, staged bool) []TemplateError {
	if !TemplateTypeAvailable(t.EventType, staged) {
		return []TemplateError{unknownTemplateType(t.EventType)}
	}
	return validateParts(t)
}

func unknownTemplateType(eventType string) TemplateError {
	return TemplateError{EventType: eventType, Part: "eventType", Code: TemplateEventType, Message: fmt.Sprintf("%q is not an event type with templates.", eventType)}
}

// validateParts checks the template against its event context, independently of API availability.
func validateParts(t contract.Template) []TemplateError {
	var errs []TemplateError
	report := func(part, code, message string) {
		errs = append(errs, TemplateError{EventType: t.EventType, Part: part, Code: code, Message: message})
	}
	root := rootSchema(t.EventType)
	if root == nil {
		return []TemplateError{unknownTemplateType(t.EventType)}
	}
	for _, part := range []struct {
		name, source string
		limit        int
		required     bool
	}{
		{"subject", t.Subject, maxSubjectBytes, true},
		{"text", t.Text, maxTextBytes, true},
		{"html", t.HTML, maxHTMLBytes, false},
	} {
		switch {
		case strings.TrimSpace(part.source) == "":
			if part.required {
				report(part.name, TemplateRequired, "Enter a "+part.name+" template.")
			}
			continue
		case len(part.source) > part.limit:
			report(part.name, TemplateTooLarge, fmt.Sprintf("The %s template is longer than %d bytes.", part.name, part.limit))
			continue
		case !utf8.ValidString(part.source):
			report(part.name, TemplateEncoding, "The "+part.name+" template is not valid UTF-8.")
			continue
		}
		tmpl, err := parse(part.source)
		if err != nil {
			report(part.name, TemplateSyntax, syntaxMessage(part.name, err))
			continue
		}
		checkTags(tmpl.Tags(), []*node{root}, func(code, message string) { report(part.name, code, message) })
	}
	return errs
}

func syntaxMessage(part string, err error) string {
	var parseError mustache.ParseError
	if errors.As(err, &parseError) {
		return fmt.Sprintf("The %s template has a syntax error on line %d: %s.", part, parseError.Line, strings.TrimPrefix(err.Error(), fmt.Sprintf("line %d: ", parseError.Line)))
	}
	return fmt.Sprintf("The %s template has a syntax error.", part)
}

// resolve follows Mustache name resolution: the first name segment is found
// in the innermost scope that has it, and the rest must follow from there.
func resolve(scopes []*node, name string) *node {
	if name == "." {
		return scopes[len(scopes)-1]
	}
	parts := strings.Split(name, ".")
	var current *node
	for i := len(scopes) - 1; i >= 0 && current == nil; i-- {
		if scopes[i].kind == "object" {
			current = scopes[i].child(parts[0])
		}
	}
	for _, part := range parts[1:] {
		if current == nil || current.kind != "object" {
			return nil
		}
		current = current.child(part)
	}
	return current
}

func checkTags(tags []mustache.Tag, scopes []*node, report func(code, message string)) {
	for _, tag := range tags {
		switch tag.Type() {
		case mustache.Variable:
			n := resolve(scopes, tag.Name())
			switch {
			case n == nil:
				report(TemplateUnknownVariable, fmt.Sprintf("Unknown variable %q.", tag.Name()))
			case n.kind == "object" || n.kind == "list":
				report(TemplateNotScalar, fmt.Sprintf("%q is a %s; use it as a section.", tag.Name(), n.kind))
			}
		case mustache.Section, mustache.InvertedSection:
			n := resolve(scopes, tag.Name())
			if n == nil {
				report(TemplateUnknownVariable, fmt.Sprintf("Unknown section %q.", tag.Name()))
				checkTags(tag.Tags(), append(slices.Clip(scopes), str("")), report)
				continue
			}
			inner := scopes
			if tag.Type() == mustache.Section {
				pushed := n
				if n.kind == "list" {
					pushed = n.item
				}
				inner = append(slices.Clip(scopes), pushed)
			}
			checkTags(tag.Tags(), inner, report)
		default:
			report(TemplatePartial, fmt.Sprintf("Partials such as %q are not supported.", tag.Name()))
		}
	}
}

// noPartials makes a partial a render error instead of a file read.
type noPartials struct{}

func (noPartials) Get(name string) (string, error) {
	return "", fmt.Errorf("partial %q is not supported", name)
}

// parse always renders raw: plain-text parts are not escaped and HTML parts
// receive a context whose strings are already HTML-escaped, so triple
// mustaches and & tags cannot bypass escaping either.
func parse(source string) (*mustache.Template, error) {
	return mustache.ParseStringPartialsRaw(source, noPartials{}, true)
}

// Rendered is a rendered message.
type Rendered struct {
	Subject string
	Text    string
	HTML    string
}

// Render renders t for event. Templates are validated on save; Render
// validates again so a stale override cannot reach outside its context.
func Render(t contract.Template, event contract.Envelope) (Rendered, error) {
	if errs := validateParts(t); len(errs) != 0 {
		return Rendered{}, errs[0]
	}
	context, err := templateContext(event)
	if err != nil {
		return Rendered{}, err
	}
	var out Rendered
	if out.Subject, err = renderPart(t.Subject, context); err != nil {
		return Rendered{}, err
	}
	// One line, short enough that its encoded form stays within the
	// 998-character header line limit.
	out.Subject = strings.Join(strings.Fields(out.Subject), " ")
	if len(out.Subject) > maxRenderedSubject {
		out.Subject = strings.ToValidUTF8(out.Subject[:maxRenderedSubject], "")
	}
	if out.Text, err = renderPart(t.Text, context); err != nil {
		return Rendered{}, err
	}
	if t.HTML != "" {
		if out.HTML, err = renderPart(t.HTML, escapeContext(context)); err != nil {
			return Rendered{}, err
		}
	}
	return out, nil
}

type limitedBuffer struct{ bytes.Buffer }

var errRenderedTooLarge = errors.New("rendered template is too large")

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxRenderedBytes {
		return 0, errRenderedTooLarge
	}
	return b.Buffer.Write(p)
}

func renderPart(source string, context map[string]any) (string, error) {
	tmpl, err := parse(source)
	if err != nil {
		return "", err
	}
	var out limitedBuffer
	if err := tmpl.FRender(&out, context); err != nil {
		return "", err
	}
	return out.String(), nil
}

// templateContext copies only the fields declared for the event type.
func templateContext(event contract.Envelope) (map[string]any, error) {
	root := rootSchema(event.Type)
	definition, ok := eventCatalog.definitions[event.Type]
	if root == nil || !ok {
		return nil, fmt.Errorf("event type %q has no templates", event.Type)
	}
	var data any = map[string]any{}
	if len(event.Data) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(event.Data))
		decoder.UseNumber()
		if err := decoder.Decode(&data); err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"event": map[string]any{
			"id": event.ID, "type": event.Type, "time": event.Time.UTC().Format(time.RFC3339),
			"description": definition.event.Description, "test": event.Type == contract.Test,
		},
		"instance": map[string]any{"name": event.Instance.Name, "url": event.Instance.URL},
		"actor":    map[string]any{"type": event.Actor.Type, "id": event.Actor.ID},
		"subject":  map[string]any{"kind": event.Subject.Kind, "id": event.Subject.ID, "slot": event.Subject.Slot},
		"data":     project(root.child("data"), data),
	}, nil
}

func project(schema *node, value any) any {
	switch schema.kind {
	case "object":
		in, _ := value.(map[string]any)
		out := make(map[string]any, len(schema.fields))
		for _, f := range schema.fields {
			if v, ok := in[f.name]; ok {
				if projected := project(f.node, v); projected != nil {
					out[f.name] = projected
				}
			}
		}
		return out
	case "list":
		in, _ := value.([]any)
		out := make([]any, 0, len(in))
		for _, v := range in {
			if projected := project(schema.item, v); projected != nil {
				out = append(out, projected)
			}
		}
		return out
	case "number":
		switch n := value.(type) {
		case json.Number:
			if i, err := n.Int64(); err == nil {
				return i
			}
			if v, err := n.Float64(); err == nil {
				return v
			}
		}
		return nil
	case "boolean":
		if b, ok := value.(bool); ok {
			return b
		}
		return nil
	default:
		switch v := value.(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		}
		return nil
	}
}

func escapeContext(value any) map[string]any {
	var escape func(any) any
	escape = func(value any) any {
		switch v := value.(type) {
		case string:
			return html.EscapeString(v)
		case map[string]any:
			out := make(map[string]any, len(v))
			for key, item := range v {
				out[key] = escape(item)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, item := range v {
				out[i] = escape(item)
			}
			return out
		default:
			return v
		}
	}
	return escape(value).(map[string]any)
}

// TemplateFor returns the target's override for an event type or the default.
func TemplateFor(overrides []contract.Template, eventType string) contract.Template {
	for _, t := range overrides {
		if t.EventType == eventType {
			return t
		}
	}
	return DefaultTemplate(eventType)
}
