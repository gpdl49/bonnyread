# Notification template variables

Generated from `templates.go` by `go test ./internal/platform/notify -run TestTemplateDocs -update-template-docs`. Templates are logic-less Mustache (D26, `docs/spec/12-platform.md` PLT-154). Use a list inside a section, for example `{{#data.targets}}{{itemId}}{{/data.targets}}`; `name[].field` marks a field of each list item. HTML bodies receive HTML-escaped values. Fields that backup sanitisation strips, such as a download `reason`, are not available.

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |

Default subject: `Download needs attention: {{data.releaseTitle}}`

## `download.attention`

A download policy condition needs attention.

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |
| `data.condition` | string | The download policy condition that holds (DLD-057). |

Default subject: `Download condition: {{data.condition}}: {{data.releaseTitle}}`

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |
| `data.file` | object | The imported media file. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.seriesFolder` | object | Series folder changed by a pack import. |
| `data.seriesFolder.rootId` | string | Root folder ID. |
| `data.seriesFolder.path` | string | Path relative to the root folder. |
| `data.source` | string | Import source: download or rescan. |
| `data.sourcePath` | string | Path the file was imported from. |
| `data.inode` | string | Source inode, when known. |
| `data.transferMethod` | string | How the file was placed. |
| `data.fromScan` | boolean | True when a library scan found the file in place; the download fields are then empty. |

Default subject: `Imported: {{#data.pack}}{{series}} · Season {{season}}{{/data.pack}}{{^data.pack}}{{data.file.path}}{{/data.pack}}`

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |

Default subject: `Download imported: {{data.releaseTitle}}`

## `file.upgraded`

A media file replaced the files it upgraded.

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
| `data` | object | Upgrade data. |
| `data.file` | object | The new media file. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.retired` | list | Files the new file replaced. |
| `data.retired[].id` | string | Media file ID. |
| `data.retired[].rootId` | string | Root folder ID. |
| `data.retired[].path` | string | Path relative to the root folder. |
| `data.retired[].recyclePath` | string | Path in the recycle bin, when the file was kept there. |
| `data.slot` | string | Slot name. |
| `data.itemId` | string | Item ID. |
| `data.downloadId` | string | Download ID, when a download was imported. |

Default subject: `Upgraded: {{data.file.path}}`

## `file.deleted`

A media file was removed from the library.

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
| `data` | object | Deletion data. |
| `data.file` | object | The removed media file. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.reason` | string | upgrade, missing_from_disk, user_delete, manual_override, item_deleted or slot_removed. |
| `data.slot` | string | Slot name, when known. |
| `data.itemId` | string | Item ID, when known. |

Default subject: `Removed: {{data.file.path}}`

## `import.completed`

An import finished: imported, not an upgrade, or failed.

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
| `data` | object | Import outcome data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.status` | string | imported, not_an_upgrade or failed. |
| `data.targets` | list | Per-target results. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.targets[].result` | string | imported, not_wanted, rejected, skipped, superseded or pending. |
| `data.targets[].reason` | string | Rejection code, when rejected. |
| `data.targets[].mediaFileId` | string | Media file ID, when imported. |
| `data.targets[].transferMethod` | string | How the file was placed, when imported. |
| `data.overrides` | list | Overridable rejection codes the reason policy accepted (05-downloads.md DLD-085). |

Default subject: `Import {{data.status}}: {{data.releaseTitle}}`

## `import.rejected`

An import was refused.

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
| `data` | object | Import refusal data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.next` | string | What the reason policy did: fail, imported, blocked or retry. |
| `data.rejections` | list | The rejections. |
| `data.rejections[].code` | string | Rejection code (06-import.md IMP-030). |
| `data.rejections[].class` | string | Reason class (05-downloads.md DLD-084). |
| `data.rejections[].scope` | string | request, unit, file or placement. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |

Default subject: `Import refused: {{data.releaseTitle}}`

## `file.renamed`

A media file was renamed or moved in its root folder.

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
| `data` | object | Rename data. |
| `data.file` | object | The renamed media file, at its new path. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.from` | string | Old path relative to the root folder. |
| `data.to` | string | New path relative to the root folder. |
| `data.extrasMoved` | number | Sidecar files moved with it. |
| `data.itemId` | string | Item ID, when known. |
| `data.slot` | string | Slot name, when known. |

Default subject: `Renamed: {{data.to}}`

## `extra.written`

Bonnyread wrote a sidecar file next to a media file.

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
| `data` | object | Sidecar data. |
| `data.extra` | object | The sidecar file. |
| `data.extra.id` | string | Extra file ID. |
| `data.extra.rootId` | string | Root folder ID. |
| `data.extra.path` | string | Path relative to the root folder. |
| `data.extra.kind` | string | Sidecar kind, for example nfo or subtitle. |
| `data.fileId` | string | ID of the media file it belongs to. |
| `data.itemId` | string | Item ID, when known. |
| `data.slot` | string | Slot name, when known. |

Default subject: `Sidecar written: {{data.extra.path}}`

## `extra.deleted`

A sidecar file of a media file was removed.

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
| `data` | object | Sidecar data. |
| `data.extra` | object | The sidecar file. |
| `data.extra.id` | string | Extra file ID. |
| `data.extra.rootId` | string | Root folder ID. |
| `data.extra.path` | string | Path relative to the root folder. |
| `data.extra.kind` | string | Sidecar kind, for example nfo or subtitle. |
| `data.fileId` | string | ID of the media file it belongs to. |
| `data.itemId` | string | Item ID, when known. |
| `data.slot` | string | Slot name, when known. |

Default subject: `Sidecar removed: {{data.extra.path}}`

## `download.extraction_failed`

Extracting a completed download failed.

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
| `data.reasonCode` | string | Typed import-block reason. |
| `data.reasonText` | string | Display text for the typed import-block reason. |
| `data.pack` | object | Season pack, when the download covers a pack. |
| `data.pack.series` | string | Series title. |
| `data.pack.season` | number | Season number. |
| `data.pack.episodes` | list | Episodes in the pack. |
| `data.pack.episodes[].number` | number | Episode number. |
| `data.pack.episodes[].result` | string | Episode outcome in plain words. |
| `data.pack.episodes[].reasonCode` | string | Typed reason for an episode that was not imported. |
| `data.pack.episodes[].reasonText` | string | Display text for the episode reason. |
| `data.pack.episodes[].replacements` | list | Files replaced for this episode. |
| `data.pack.episodes[].replacements[].rootId` | string | Old root folder ID. |
| `data.pack.episodes[].replacements[].path` | string | Old path relative to the root folder. |
| `data.pack.episodes[].replacements[].quality` | string | Old file quality. |
| `data.pack.episodes[].replacements[].newRootId` | string | New root folder ID. |
| `data.pack.episodes[].replacements[].newPath` | string | New path relative to the root folder. |

Default subject: `Extraction failed: {{data.releaseTitle}}`

## `download.processing_requested`

A completed download is held for an external processing tool.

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
| `data` | object | Processing hold data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |
| `data.indexerId` | string | Indexer of the release, when known. |
| `data.releaseSizeBytes` | number | Advertised release size, when known. |
| `data.ruleId` | string | The processing rule that holds the download. |
| `data.workingDirectory` | string | The bonnyread-owned directory holding the files. |
| `data.deadline` | string | When the hold times out (RFC 3339). |
| `data.files` | list | The held media files. |
| `data.files[].path` | string | Path relative to the working directory. |
| `data.files[].size` | number | Size in bytes. |
| `data.files[].class` | string | File class. |

Default subject: `Processing requested: {{data.releaseTitle}}`

## `download.processing_timed_out`

An external processing hold passed its deadline.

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
| `data` | object | Processing hold data. |
| `data.downloadId` | string | Download ID. |
| `data.releaseTitle` | string | Release title as grabbed. |
| `data.targets` | list | Items and slots the download feeds. |
| `data.targets[].itemId` | string | Item ID. |
| `data.targets[].slot` | string | Slot name. |
| `data.actions` | list | Manual actions offered for the download. |
| `data.indexerId` | string | Indexer of the release, when known. |
| `data.releaseSizeBytes` | number | Advertised release size, when known. |
| `data.ruleId` | string | The processing rule that holds the download. |
| `data.workingDirectory` | string | The bonnyread-owned directory holding the files. |
| `data.deadline` | string | When the hold times out (RFC 3339). |
| `data.files` | list | The held media files. |
| `data.files[].path` | string | Path relative to the working directory. |
| `data.files[].size` | number | Size in bytes. |
| `data.files[].class` | string | File class. |

Default subject: `Processing timed out: {{data.releaseTitle}}`

## `irc.disconnected`

An IRC announce network lost its connection.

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
| `data` | object | IRC network data. |
| `data.networkId` | string | IRC network ID. |
| `data.networkName` | string | IRC network name. |
| `data.state` | string | Connection state: disconnected or auth_failed. |

Default subject: `IRC disconnected: {{data.networkName}}`

## `subtitle.downloaded`

A subtitle was downloaded for a media file.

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
| `data` | object | Subtitle data. |
| `data.file` | object | The media file the subtitle belongs to. |
| `data.file.id` | string | Media file ID. |
| `data.file.rootId` | string | Root folder ID. |
| `data.file.path` | string | Path relative to the root folder. |
| `data.file.sizeBytes` | number | File size in bytes. |
| `data.language` | string | Subtitle language (ISO 639). |
| `data.hearingImpaired` | boolean | True for a hearing-impaired subtitle. |
| `data.forced` | boolean | True for a forced subtitle. |
| `data.provider` | string | Subtitle provider ID. |
| `data.itemId` | string | Item ID. |
| `data.slot` | string | Slot name. |

Default subject: `Subtitle downloaded: {{data.file.path}} ({{data.language}})`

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
