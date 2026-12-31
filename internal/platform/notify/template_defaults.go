package notify

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
)

const textFooter = "\n--\n{{instance.name}} · {{instance.url}}\nEvent {{event.type}} at {{event.time}}\n"

func htmlPage(heading, body string) string {
	return `<!doctype html>
<html><body style="font-family: system-ui, sans-serif; line-height: 1.5; color: #1b1b1f;">
<h2 style="font-size: 1.15rem;">` + heading + `</h2>
` + body + `
<p style="color: #5f6368; font-size: .85rem;"><a href="{{instance.url}}">{{instance.name}}</a> · {{event.type}} at {{event.time}}</p>
</body></html>
`
}

const packTitle = "{{series}} · Season {{season}}"
const packText = "{{#data.pack}}" + packTitle + "\n{{#episodes}}Episode {{number}}: {{result}}{{#reasonText}}. {{reasonText}}{{/reasonText}}{{#replacements}}. Replaced {{path}} ({{quality}}) with {{newPath}}{{/replacements}}\n{{/episodes}}{{/data.pack}}"
const packHTML = `{{#data.pack}}<p>` + packTitle + `</p>
<ul>{{#episodes}}<li>Episode {{number}}: {{result}}{{#reasonText}}. {{reasonText}}{{/reasonText}}{{#replacements}}. Replaced <code>{{path}}</code> ({{quality}}) with <code>{{newPath}}</code>{{/replacements}}</li>{{/episodes}}</ul>{{/data.pack}}`
const packDownloadText = "Release: {{data.releaseTitle}}\n" + packText + "{{^data.pack}}{{#data.targets}}Item {{itemId}}, slot {{slot}}\n{{/data.targets}}{{/data.pack}}Download: {{data.downloadId}}\n"
const packDownloadHTML = `<p><strong>{{data.releaseTitle}}</strong></p>
` + packHTML + `
{{^data.pack}}<ul>{{#data.targets}}<li>Item {{itemId}}, slot {{slot}}</li>{{/data.targets}}</ul>{{/data.pack}}
<p>Download {{data.downloadId}}</p>`

const downloadText = "Release: {{data.releaseTitle}}\n{{#data.targets}}Item {{itemId}}, slot {{slot}}\n{{/data.targets}}Download: {{data.downloadId}}\n"
const downloadHTML = `<p><strong>{{data.releaseTitle}}</strong></p>
<ul>{{#data.targets}}<li>Item {{itemId}}, slot {{slot}}</li>{{/data.targets}}</ul>
<p>Download {{data.downloadId}}</p>`

const healthText = "Check: {{data.checkId}}\nCode: {{data.code}}\nSeverity: {{data.severity}}\nSubject: {{data.subject}}\n"
const healthHTML = `<p>Check <code>{{data.checkId}}</code> reported <strong>{{data.code}}</strong> ({{data.severity}}) for {{data.subject}}.</p>`

var defaultTemplates = map[string]contract.Template{
	contract.Grabbed: {
		Subject: "Grabbed: {{data.releaseTitle}}",
		Text:    "Bonnyread grabbed a release.\n\n" + packDownloadText + textFooter,
		HTML:    htmlPage("Release grabbed", packDownloadHTML),
	},
	contract.DownloadFailed: {
		Subject: "Download failed: {{data.releaseTitle}}",
		Text:    "A download failed. Open Bonnyread for the reason.\n\n" + packDownloadText + textFooter,
		HTML:    htmlPage("Download failed", `<p>A download failed. Open Bonnyread for the reason.</p>`+"\n"+packDownloadHTML),
	},
	contract.ManualInteraction: {
		Subject: "Download needs attention: {{data.releaseTitle}}",
		Text:    "{{^data.pack}}{{#data.reasonText}}{{data.reasonText}}\n{{/data.reasonText}}{{/data.pack}}Available actions:{{#data.actions}} {{.}}{{/data.actions}}\n\n" + packDownloadText + textFooter,
		HTML: htmlPage("Download needs attention", `{{^data.pack}}{{#data.reasonText}}<p>{{data.reasonText}}</p>{{/data.reasonText}}{{/data.pack}}
<p>Available actions:{{#data.actions}} {{.}}{{/data.actions}}</p>`+"\n"+packDownloadHTML),
	},
	contract.Attention: {
		Subject: "Download condition: {{data.condition}}: {{data.releaseTitle}}",
		Text:    "A download policy condition holds ({{data.condition}}). Open Bonnyread to check the download.\n\n" + downloadText + textFooter,
		HTML:    htmlPage("Download needs attention", `<p>A download policy condition holds (<strong>{{data.condition}}</strong>). Open Bonnyread to check the download.</p>`+"\n"+downloadHTML),
	},
	contract.FileImported: {
		Subject: "Imported: {{#data.pack}}" + packTitle + "{{/data.pack}}{{^data.pack}}{{data.file.path}}{{/data.pack}}",
		Text: "{{^data.pack}}Bonnyread imported a media file.{{#data.fromScan}} A library scan found it in place.{{/data.fromScan}}\n\nFile: {{data.file.path}}\nSize: {{data.file.sizeBytes}} bytes\nRoot folder: {{data.file.rootId}}\n" +
			"Transfer: {{data.transferMethod}}\n{{/data.pack}}" + packDownloadText + textFooter,
		HTML: htmlPage("Import recorded", `{{^data.pack}}<p><strong>{{data.file.path}}</strong> ({{data.file.sizeBytes}} bytes) in root folder {{data.file.rootId}}, by {{data.transferMethod}}.{{#data.fromScan}} A library scan found it in place.{{/data.fromScan}}</p>{{/data.pack}}`+"\n"+packDownloadHTML),
	},
	contract.FileUpgraded: {
		Subject: "Upgraded: {{data.file.path}}",
		Text: "Bonnyread upgraded a media file.\n\nNew file: {{data.file.path}}\nSize: {{data.file.sizeBytes}} bytes\nRoot folder: {{data.file.rootId}}\nSlot: {{data.slot}}\n" +
			"{{#data.retired}}Replaced: {{path}}\n{{/data.retired}}" + textFooter,
		HTML: htmlPage("Media file upgraded", `<p><strong>{{data.file.path}}</strong> ({{data.file.sizeBytes}} bytes) in root folder {{data.file.rootId}}, slot {{data.slot}}.</p>
<ul>{{#data.retired}}<li>Replaced {{path}}</li>{{/data.retired}}</ul>`),
	},
	contract.FileDeleted: {
		Subject: "Removed: {{data.file.path}}",
		Text:    "A media file was removed from the library.\n\nFile: {{data.file.path}}\nRoot folder: {{data.file.rootId}}\nReason: {{data.reason}}\n" + textFooter,
		HTML:    htmlPage("Media file removed", `<p><strong>{{data.file.path}}</strong> in root folder {{data.file.rootId}} was removed from the library (<code>{{data.reason}}</code>).</p>`),
	},
	contract.ImportCompleted: {
		Subject: "Import {{data.status}}: {{data.releaseTitle}}",
		Text:    "An import finished: {{data.status}}.\n\nRelease: {{data.releaseTitle}}\n{{#data.targets}}Item {{itemId}}, slot {{slot}}: {{result}} {{reason}}\n{{/data.targets}}Download: {{data.downloadId}}\n" + textFooter,
		HTML: htmlPage("Import finished", `<p><strong>{{data.releaseTitle}}</strong>: {{data.status}}</p>
<ul>{{#data.targets}}<li>Item {{itemId}}, slot {{slot}}: {{result}} {{reason}}</li>{{/data.targets}}</ul>
<p>Download {{data.downloadId}}</p>`),
	},
	contract.ImportRejected: {
		Subject: "Import refused: {{data.releaseTitle}}",
		Text:    "An import was refused ({{data.next}}).\n\nRelease: {{data.releaseTitle}}\n{{#data.rejections}}Reason: {{code}} ({{class}})\n{{/data.rejections}}Download: {{data.downloadId}}\n" + textFooter,
		HTML: htmlPage("Import refused", `<p><strong>{{data.releaseTitle}}</strong> was refused ({{data.next}}).</p>
<ul>{{#data.rejections}}<li><code>{{code}}</code> ({{class}})</li>{{/data.rejections}}</ul>
<p>Download {{data.downloadId}}</p>`),
	},
	contract.FileRenamed: {
		Subject: "Renamed: {{data.to}}",
		Text:    "A media file was renamed.\n\nFrom: {{data.from}}\nTo: {{data.to}}\nRoot folder: {{data.file.rootId}}\n" + textFooter,
		HTML:    htmlPage("Media file renamed", `<p><code>{{data.from}}</code> → <strong>{{data.to}}</strong> in root folder {{data.file.rootId}}.</p>`),
	},
	contract.ExtraWritten: {
		Subject: "Sidecar written: {{data.extra.path}}",
		Text:    "Bonnyread wrote a sidecar file.\n\nFile: {{data.extra.path}}\nKind: {{data.extra.kind}}\nRoot folder: {{data.extra.rootId}}\n" + textFooter,
		HTML:    htmlPage("Sidecar written", `<p><strong>{{data.extra.path}}</strong> ({{data.extra.kind}}) in root folder {{data.extra.rootId}}.</p>`),
	},
	contract.ExtraDeleted: {
		Subject: "Sidecar removed: {{data.extra.path}}",
		Text:    "A sidecar file was removed.\n\nFile: {{data.extra.path}}\nKind: {{data.extra.kind}}\nRoot folder: {{data.extra.rootId}}\n" + textFooter,
		HTML:    htmlPage("Sidecar removed", `<p><strong>{{data.extra.path}}</strong> ({{data.extra.kind}}) in root folder {{data.extra.rootId}} was removed.</p>`),
	},
	contract.ExtractionFailed: {
		Subject: "Extraction failed: {{data.releaseTitle}}",
		Text:    "Extracting a completed download failed. Open Bonnyread for the reason.\n\n" + downloadText + textFooter,
		HTML:    htmlPage("Extraction failed", `<p>Extracting a completed download failed. Open Bonnyread for the reason.</p>`+"\n"+downloadHTML),
	},
	contract.ProcessingRequested: {
		Subject: "Processing requested: {{data.releaseTitle}}",
		Text:    "A completed download waits for external processing in {{data.workingDirectory}} until {{data.deadline}}.\n\n{{#data.files}}File: {{path}} ({{size}} bytes)\n{{/data.files}}" + downloadText + textFooter,
		HTML:    htmlPage("Processing requested", `<p>A completed download waits for external processing in <code>{{data.workingDirectory}}</code> until {{data.deadline}}.</p>`+"\n<ul>{{#data.files}}<li>{{path}} ({{size}} bytes)</li>{{/data.files}}</ul>\n"+downloadHTML),
	},
	contract.ProcessingTimedOut: {
		Subject: "Processing timed out: {{data.releaseTitle}}",
		Text:    "External processing did not finish by {{data.deadline}}. Open Bonnyread to release or fail the download.\n\n" + downloadText + textFooter,
		HTML:    htmlPage("Processing timed out", `<p>External processing did not finish by {{data.deadline}}. Open Bonnyread to release or fail the download.</p>`+"\n"+downloadHTML),
	},
	contract.IRCDisconnected: {
		Subject: "IRC disconnected: {{data.networkName}}",
		Text:    "An IRC announce network lost its connection. Bonnyread keeps reconnecting and catches up through RSS meanwhile.\n\nNetwork: {{data.networkName}}\nState: {{data.state}}\n" + textFooter,
		HTML:    htmlPage("IRC network disconnected", `<p>IRC network <strong>{{data.networkName}}</strong> is <code>{{data.state}}</code>. Bonnyread keeps reconnecting and catches up through RSS meanwhile.</p>`),
	},
	contract.SubtitleDownloaded: {
		Subject: "Subtitle downloaded: {{data.file.path}} ({{data.language}})",
		Text:    "Bonnyread downloaded a subtitle.\n\nFile: {{data.file.path}}\nLanguage: {{data.language}}\nProvider: {{data.provider}}\n" + textFooter,
		HTML:    htmlPage("Subtitle downloaded", `<p>A {{data.language}} subtitle from {{data.provider}} was downloaded for <strong>{{data.file.path}}</strong>.</p>`),
	},
	contract.DownloadImported: {
		Subject: "Download imported: {{data.releaseTitle}}",
		Text:    "Bonnyread finished importing a download.\n\n" + packDownloadText + textFooter,
		HTML:    htmlPage("Download imported", packDownloadHTML),
	},
	contract.HealthFailed: {
		Subject: "[{{data.severity}}] Health issue: {{data.code}}",
		Text:    "A health issue opened or changed severity.\n\n" + healthText + textFooter,
		HTML:    htmlPage("Health issue", healthHTML),
	},
	contract.HealthRestored: {
		Subject: "Resolved: {{data.code}}",
		Text:    "A health issue resolved.\n\n" + healthText + textFooter,
		HTML:    htmlPage("Health issue resolved", healthHTML),
	},
	contract.JobFailed: {
		Subject: "Job failed: {{data.action}}",
		Text:    "A workflow job exhausted its attempts.\n\nJob: {{data.jobId}}\nAction: {{data.action}}\nAttempts: {{data.attempts}}\n" + textFooter,
		HTML:    htmlPage("Job failed", `<p>Job {{data.jobId}} ({{data.action}}) failed after {{data.attempts}} attempts.</p>`),
	},
	contract.PluginDisabled: {
		Subject: "Plug-in disabled: {{data.pluginId}} {{data.version}}",
		Text:    "A plug-in was disabled after repeated failures. It receives no calls until an administrator re-enables it.\n\nPlug-in: {{data.pluginId}}\nVersion: {{data.version}}\n" + textFooter,
		HTML:    htmlPage("Plug-in disabled", `<p>Plug-in {{data.pluginId}} {{data.version}} was disabled after repeated failures. It receives no calls until an administrator re-enables it.</p>`),
	},
	contract.ProfileUpdateBlocked: {
		Subject: "Profile update blocked: {{data.databaseName}}",
		Text:    "A profile database update is blocked. The previous version stays in effect. Open Bonnyread for details.\n\nDatabase: {{data.databaseName}}\nReason: {{data.reason}}\nFile: {{data.file}}\nCommit: {{data.commit}}\n" + textFooter,
		HTML:    htmlPage("Profile update blocked", `<p>The update of profile database {{data.databaseName}} is blocked (<code>{{data.reason}}</code>). The previous version stays in effect. Open Bonnyread for details.</p>`),
	},
	contract.ProfilePublishFailed: {
		Subject: "Profile publish failed: {{data.databaseName}}",
		Text:    "Publishing profile drafts did not succeed. The drafts are kept. If the outcome is unknown, check the repository before publishing again.\n\nDatabase: {{data.databaseName}}\nStage: {{data.stage}}\nOutcome: {{data.outcome}}\n" + textFooter,
		HTML:    htmlPage("Profile publish failed", `<p>Publishing the drafts of profile database {{data.databaseName}} did not succeed (stage <code>{{data.stage}}</code>, outcome <code>{{data.outcome}}</code>). The drafts are kept.</p>`),
	},
	contract.ProfileConflictPending: {
		Subject: "Profile conflicts to resolve: {{data.databaseName}}",
		Text:    "A profile database pull left local changes in conflict. Your values stay in effect until you resolve them.\n\nDatabase: {{data.databaseName}}\nConflicts: {{data.conflicts}}\nItem: {{data.entityName}}\n" + textFooter,
		HTML:    htmlPage("Profile conflicts to resolve", `<p>A pull of profile database {{data.databaseName}} left {{data.conflicts}} local change(s) in conflict. Your values stay in effect until you resolve them.</p>`),
	},
	contract.RequestFulfilmentFailed: {
		Subject: "Request {{subject.id}} cannot be fulfilled",
		Text:    "An approved request cannot be fulfilled until someone acts. Open Bonnyread for details.\n\nRequest: {{data.requestId}}\nSlot: {{subject.slot}}\nState: {{data.state}}\nReason: {{data.reason}}\n" + textFooter,
		HTML:    htmlPage("Request cannot be fulfilled", `<p>Approved request {{data.requestId}} in slot {{subject.slot}} is {{data.state}} because of <code>{{data.reason}}</code>. Open Bonnyread for details.</p>`),
	},
	contract.RequestCreated: {
		Subject: "Request {{data.requestId}} is waiting for approval",
		Text:    "A request is waiting for approval. Open Bonnyread for details.\n\nRequest {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) is waiting for approval.\n" + textFooter,
		HTML:    htmlPage("Request waiting for approval", `<p>Request {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) is waiting for approval. Open Bonnyread for details.</p>`),
	},
	contract.RequestAvailable: {
		Subject: "Request {{data.requestId}} is available",
		Text:    "Your request is available. Open Bonnyread for details.\n\nRequest {{data.requestId}} in slot {{data.slotId}} is complete.\n" + textFooter,
		HTML:    htmlPage("Request available", `<p>Your request {{data.requestId}} in slot {{data.slotId}} is complete. Open Bonnyread for details.</p>`),
	},
	contract.RequestApproved: {
		Subject: "Request {{data.requestId}} approved",
		Text:    "A request was approved. Open Bonnyread for details.\n\nRequest {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was approved.\n" + textFooter,
		HTML:    htmlPage("Request approved", `<p>Request {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was approved. Open Bonnyread for details.</p>`),
	},
	contract.RequestDeclined: {
		Subject: "Request {{data.requestId}} declined",
		Text:    "A request was declined. Open Bonnyread for details.\n\nRequest {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was declined.\n" + textFooter,
		HTML:    htmlPage("Request declined", `<p>Request {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was declined. Open Bonnyread for details.</p>`),
	},
	contract.RequestWithdrawn: {
		Subject: "Request {{data.requestId}} withdrawn",
		Text:    "A request was withdrawn. Open Bonnyread for details.\n\nRequest {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was withdrawn.\n" + textFooter,
		HTML:    htmlPage("Request withdrawn", `<p>Request {{data.requestId}} ({{data.mediaKind}}, slot {{data.slotId}}) was withdrawn. Open Bonnyread for details.</p>`),
	},
	contract.IssueCreated: {
		Subject: "Issue {{data.issueId}} reported",
		Text:    "A problem with a library title was reported. Open Bonnyread for details.\n\nA {{data.kind}} issue ({{data.issueId}}) was reported on title {{data.titleId}}.\n" + textFooter,
		HTML:    htmlPage("Issue reported", `<p>A {{data.kind}} issue ({{data.issueId}}) was reported on title {{data.titleId}}. Open Bonnyread for details.</p>`),
	},
	contract.IssueCommented: {
		Subject: "New comment on issue {{data.issueId}}",
		Text:    "Someone commented on an issue. Open Bonnyread for details.\n\nIssue {{data.issueId}} on title {{data.titleId}} has a new comment.\n" + textFooter,
		HTML:    htmlPage("Issue comment", `<p>Issue {{data.issueId}} on title {{data.titleId}} has a new comment. Open Bonnyread for details.</p>`),
	},
	contract.IssueResolved: {
		Subject: "Issue {{data.issueId}} resolved",
		Text:    "An issue was resolved. Open Bonnyread for details.\n\nIssue {{data.issueId}} on title {{data.titleId}} was resolved.\n" + textFooter,
		HTML:    htmlPage("Issue resolved", `<p>Issue {{data.issueId}} on title {{data.titleId}} was resolved. Open Bonnyread for details.</p>`),
	},
	contract.IssueReopened: {
		Subject: "Issue {{data.issueId}} reopened",
		Text:    "An issue was reopened. Open Bonnyread for details.\n\nIssue {{data.issueId}} on title {{data.titleId}} was reopened.\n" + textFooter,
		HTML:    htmlPage("Issue reopened", `<p>Issue {{data.issueId}} on title {{data.titleId}} was reopened. Open Bonnyread for details.</p>`),
	},
	contract.Test: {
		Subject: "Bonnyread test notification",
		Text:    "This is a test notification from {{instance.name}}. Email delivery works.\n" + textFooter,
		HTML:    htmlPage("Test notification", `<p>This is a test notification from {{instance.name}}. Email delivery works.</p>`),
	},
}

// DefaultTemplate returns the built-in template of an event type.
func DefaultTemplate(eventType string) contract.Template {
	entry, ok := eventCatalog.definitions[eventType]
	if !ok {
		return contract.Template{EventType: eventType}
	}
	return entry.template
}

// SyntheticEvent builds a representative event for previews. It never reads
// stored data.
func SyntheticEvent(eventType string, instance contract.Instance, now time.Time) contract.Envelope {
	download := map[string]any{
		"downloadId": "01939d2e-7c1a-7000-8000-000000000001", "releaseTitle": "Synthetic.Movie.2024.1080p.WEB-DL-GROUP",
		"targets": []map[string]string{{"itemId": "42", "slot": "1080p"}}, "actions": []string{},
	}
	source := contract.Source{
		Actor:   contract.Actor{Type: "system", ID: "download"},
		Subject: contract.Subject{Kind: "movie", ID: "42", Slot: "1080p"},
	}
	var data any = map[string]any{}
	switch eventType {
	case contract.Grabbed, contract.DownloadFailed, contract.ManualInteraction, contract.DownloadImported:
		data = download
	case contract.Attention:
		download["condition"] = "no_progress"
		data = download
	case contract.FileImported:
		download["file"] = map[string]any{"id": "7", "rootId": "movies", "path": "Synthetic Movie (2024)/Synthetic Movie (2024).mkv", "sizeBytes": 4294967296}
		download["source"], download["sourcePath"], download["transferMethod"] = "download", "/downloads/Synthetic.Movie.2024.1080p.WEB-DL-GROUP", "copy"
		data = download
	case contract.ImportCompleted:
		data = map[string]any{"downloadId": download["downloadId"], "releaseTitle": download["releaseTitle"], "status": "imported",
			"targets": []map[string]string{{"itemId": "42", "slot": "1080p", "result": "imported", "mediaFileId": "7", "transferMethod": "hardlink"}}}
	case contract.ImportRejected:
		data = map[string]any{"downloadId": download["downloadId"], "releaseTitle": download["releaseTitle"], "next": "imported",
			"rejections": []map[string]string{{"code": "NotQualityUpgrade", "class": "not_wanted", "scope": "placement"}},
			"targets":    download["targets"]}
	case contract.FileRenamed:
		data = map[string]any{"file": map[string]any{"id": "7", "rootId": "movies", "path": "Synthetic Movie (2024)/Synthetic Movie (2024) 1080p.mkv", "sizeBytes": 4294967296},
			"from": "Synthetic Movie (2024)/Synthetic Movie (2024).mkv", "to": "Synthetic Movie (2024)/Synthetic Movie (2024) 1080p.mkv",
			"extrasMoved": 1, "itemId": "42", "slot": "1080p"}
	case contract.ExtraWritten, contract.ExtraDeleted:
		data = map[string]any{"extra": map[string]any{"id": "3", "rootId": "movies", "path": "Synthetic Movie (2024)/Synthetic Movie (2024).nfo", "kind": "nfo"},
			"fileId": "7", "itemId": "42", "slot": "1080p"}
	case contract.HealthFailed, contract.HealthRestored:
		source.Actor = contract.Actor{Type: "system", ID: "disk"}
		source.Subject = contract.Subject{Kind: "health_issue", ID: "1"}
		data = map[string]any{"id": "1", "type": eventType, "checkId": "disk", "code": "space.low", "severity": "warning", "subject": "movies"}
	case contract.JobFailed:
		source.Subject = contract.Subject{Kind: "job", ID: "17"}
		data = map[string]any{"jobId": "17", "action": "import", "attempts": 5}
	case contract.PluginDisabled:
		source.Actor = contract.Actor{Type: "system", ID: "plugins"}
		source.Subject = contract.Subject{Kind: "plugin", ID: "01939d2e-7c1a-7000-8000-000000000002"}
		data = map[string]any{"id": "01939d2e-7c1a-7000-8000-000000000002", "pluginId": "example.subtitles", "version": "1.3.0", "reason": "auto"}
	case contract.ProfileUpdateBlocked, contract.ProfilePublishFailed, contract.ProfileConflictPending:
		source.Actor = contract.Actor{Type: "system", ID: "pcd_sync"}
		source.Subject = contract.Subject{Kind: "profile_database", ID: "1"}
		profile := map[string]any{"databaseId": "1", "databaseName": "Dictionarry", "commit": "0123456789abcdef0123456789abcdef01234567"}
		switch eventType {
		case contract.ProfileUpdateBlocked:
			profile["reason"], profile["file"] = "operation_failed", "ops/12.example.sql"
		case contract.ProfilePublishFailed:
			source.Actor.ID = "pcd_publish"
			profile["stage"], profile["outcome"] = "push", "unknown"
		default:
			profile["conflicts"], profile["entityId"], profile["entityKind"], profile["entityName"] = 1, "7", "quality_profile", "1080p Quality"
		}
		data = profile
	case contract.RequestAvailable:
		source.Actor = contract.Actor{Type: "system", ID: "request.availability_changed"}
		source.Subject = contract.Subject{Kind: "request", ID: "5", Slot: "tv-hd"}
		data = contract.RequestAvailabilityData{RequestID: "5", SlotID: "tv-hd", Status: "complete"}
	case contract.RequestFulfilmentFailed:
		source.Actor = contract.Actor{Type: "system", ID: "request_fulfil"}
		source.Subject = contract.Subject{Kind: "request", ID: "5", Slot: "tv-hd"}
		data = map[string]any{"requestId": "5", "state": "blocked", "reason": "monitoring_conflict"}
	case contract.RequestCreated, contract.RequestApproved, contract.RequestDeclined, contract.RequestWithdrawn:
		source.Actor = contract.Actor{Type: "user", ID: "preview"}
		source.Subject = contract.Subject{Kind: "request", ID: "5", Slot: "tv-hd"}
		status := strings.TrimPrefix(eventType, "request.")
		if status == "created" {
			status = "pending"
		}
		data = map[string]any{"requestId": "5", "status": status, "mediaKind": "tv", "slotId": "tv-hd", "autoApproved": false}
	case contract.IssueCreated, contract.IssueCommented, contract.IssueResolved, contract.IssueReopened:
		source.Actor = contract.Actor{Type: "user", ID: "preview"}
		source.Subject = contract.Subject{Kind: "issue", ID: "3"}
		status := "open"
		if eventType == contract.IssueResolved {
			status = "resolved"
		}
		issue := map[string]any{"issueId": "3", "titleId": "42", "kind": "subtitles", "status": status}
		if eventType == contract.IssueCommented {
			issue["commentId"] = "9"
		}
		data = issue
	case contract.Test:
		source.Actor = contract.Actor{Type: "user", ID: "preview"}
		source.Subject = contract.Subject{Kind: "notification_target", ID: "preview"}
	}
	source.Data, _ = json.Marshal(data)
	if strings.TrimSpace(instance.Name) == "" {
		instance.Name = "Bonnyread"
	}
	return contract.NewEnvelope(eventType, instance, source, now)
}
