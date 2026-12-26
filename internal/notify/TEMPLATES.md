# Notification template variables

Generated from `templates.go` by `go test ./internal/notify -run TestTemplateDocs -update-template-docs`. Templates are logic-less Mustache (D26, `docs/spec/12-platform.md` PLT-154). Use a list inside a section, for example `{{#data.targets}}{{itemId}}{{/data.targets}}`; `name[].field` marks a field of each list item. HTML bodies receive HTML-escaped values. Fields that backup sanitisation strips, such as a download `reason`, are not available.

## `download.grabbed`

A release was grabbed.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Download data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |

Default subject: `Grabbed: {{data.releaseTitle}}`

## `download.failed`

A download failed.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Download data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |

Default subject: `Download failed: {{data.releaseTitle}}`

## `download.manual_interaction_required`

A download needs manual intervention.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Download data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |

Default subject: `Download needs attention: {{data.releaseTitle}}`

## `file.imported`

A media file was imported.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Import data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |
| `data.file` | object | The imported media file. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.source` | string | Import source: download or rescan. |
| `data.sourcePath` | string | Path the file was imported from. |
| `data.inode` | string | Source inode, when known. |
| `data.transferMethod` | string | How the file was placed. |
| `data.fromScan` | boolean | True when a library scan found the file in place; the download fields are then empty. |

Default subject: `Imported: {{data.file.path}}`

## `download.imported`

A download was imported.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Download data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |

Default subject: `Download imported: {{data.releaseTitle}}`

## `health.failed`

A health issue opened or changed severity.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Health data. |
| `data.id` | string | Health issue ID. |
| `data.type` | string | health.failed or health.restored. |
| `data.checkId` | string | Health check ID. |
| `data.code` | string | Issue code. |
| `data.severity` | string | info, warning or error. |
| `data.subject` | string | Affected subject. |

Default subject: `[{{data.severity}}] Health issue: {{data.code}}`

## `health.restored`

A health issue resolved.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Health data. |
| `data.id` | string | Health issue ID. |
| `data.type` | string | health.failed or health.restored. |
| `data.checkId` | string | Health check ID. |
| `data.code` | string | Issue code. |
| `data.severity` | string | info, warning or error. |
| `data.subject` | string | Affected subject. |

Default subject: `Resolved: {{data.code}}`

## `job.failed`

A workflow job exhausted its attempts.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Job data. |
| `data.jobId` | string | Job ID. |
| `data.action` | string | Workflow action. |
| `data.attempts` | number | Attempts made. |

Default subject: `Job failed: {{data.action}}`

## `plugin.disabled`

A plug-in was disabled after repeated failures.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Plug-in data. |
| `data.id` | string | Plug-in version ID. |
| `data.pluginId` | string | Plug-in ID. |
| `data.version` | string | Plug-in version. |
| `data.reason` | string | Why it was disabled: auto. |

Default subject: `Plug-in disabled: {{data.pluginId}} {{data.version}}`

## `profile.update_blocked`

A profile database update is blocked; the previous version stays in effect.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Profile database data. |
| `data.databaseId` | string | Profile database ID. |
| `data.databaseName` | string | Profile database name. |
| `data.commit` | string | Upstream commit, when known. |
| `data.reason` | string | Why an update is blocked: incompatible or operation_failed. |
| `data.file` | string | Failing op file of a blocked update. |
| `data.stage` | string | Publish stage that failed. |
| `data.outcome` | string | Publish outcome: failed, stale or unknown. |
| `data.conflicts` | number | Changes newly left in conflict. |
| `data.entityId` | string | Entity ID, when every conflict is on one entity. |
| `data.entityKind` | string | Entity kind. |
| `data.entityName` | string | Entity name. |

Default subject: `Profile update blocked: {{data.databaseName}}`

## `profile.publish_failed`

Publishing profile drafts failed, or its outcome is unknown.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Profile database data. |
| `data.databaseId` | string | Profile database ID. |
| `data.databaseName` | string | Profile database name. |
| `data.commit` | string | Upstream commit, when known. |
| `data.reason` | string | Why an update is blocked: incompatible or operation_failed. |
| `data.file` | string | Failing op file of a blocked update. |
| `data.stage` | string | Publish stage that failed. |
| `data.outcome` | string | Publish outcome: failed, stale or unknown. |
| `data.conflicts` | number | Changes newly left in conflict. |
| `data.entityId` | string | Entity ID, when every conflict is on one entity. |
| `data.entityKind` | string | Entity kind. |
| `data.entityName` | string | Entity name. |

Default subject: `Profile publish failed: {{data.databaseName}}`

## `profile.conflict_pending`

A profile database pull left local changes in conflict.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Profile database data. |
| `data.databaseId` | string | Profile database ID. |
| `data.databaseName` | string | Profile database name. |
| `data.commit` | string | Upstream commit, when known. |
| `data.reason` | string | Why an update is blocked: incompatible or operation_failed. |
| `data.file` | string | Failing op file of a blocked update. |
| `data.stage` | string | Publish stage that failed. |
| `data.outcome` | string | Publish outcome: failed, stale or unknown. |
| `data.conflicts` | number | Changes newly left in conflict. |
| `data.entityId` | string | Entity ID, when every conflict is on one entity. |
| `data.entityKind` | string | Entity kind. |
| `data.entityName` | string | Entity name. |

Default subject: `Profile conflicts to resolve: {{data.databaseName}}`

## `notification.test`

A test notification.

| Variable | Type | Description |
|---|---|---|
| `event` | object | The event. |
| `event.id` | string | Event ID (ULID). |
| `event.type` | string | Event type. |
| `event.time` | string | Event time, RFC 3339 UTC. |
| `event.description` | string | Event type description. |
| `event.test` | boolean | True for a test send. |
| `instance` | object | This Bonnyread instance. |
| `instance.name` | string | Instance name. |
| `instance.url` | string | Instance URL. |
| `actor` | object | Who caused the event. |
| `actor.type` | string | user, system or schedule. |
| `actor.id` | string | Actor ID. |
| `subject` | object | What the event is about. |
| `subject.kind` | string | Subject kind. |
| `subject.id` | string | Subject ID. |
| `subject.slot` | string | Slot, when relevant. |
| `data` | object | Empty for a test notification. |

Default subject: `Bonnyread test notification`
