# Backup archives

SQLite physical backups contain a consistent `VACUUM INTO` snapshot. The weekly River schedule runs on Monday at 00:00 UTC and catches up once per interval at startup. The latest seven scheduled archives and three pre-migration snapshots are kept. Manual archives and logical exports are removed from Backups in Settings or by the operator.

| Setting | Default and use |
| --- | --- |
| `BONNYREAD_BACKUP_DIR` | `<BONNYREAD_STATE_DIR>/backups`. Archive location. |
| `BONNYREAD_BACKUP_INTERVAL` | `168h`. A Go duration of at least one minute. |
| `BONNYREAD_BACKUP_PASSPHRASE_FILE` | Unset. Read an age passphrase from a private file for archive creation and import. |
| `BONNYREAD_BACKUP_IMPORT_MAX_BYTES` | 64 GiB. Maximum uploaded archive size in bytes. |
| `BONNYREAD_BACKUP_MAX_AGE` | Unset. When configured, warn if the most recent physical archive exceeds this age. |

When a passphrase is configured, the entire archive uses age passphrase encryption and ends in `.tar.zst.age`. Keep the matching passphrase for each archive. The manifest is inside the encrypted payload. The application uses `filippo.io/age` v1.4.0 under the [BSD-3-Clause licence](https://github.com/FiloSottile/age/blob/v1.4.0/LICENSE), which is compatible with AGPL-3.0.

## Restore and logical transfer

The Backups section requires `system:manage`. Creating a backup, creating a logical export and importing an uploaded export each return a River job. Restores and successful imports stage a replacement to apply at the next restart. The previous database is kept in the state directory. The legacy pre-migration `.db` snapshots appear as downloadable files.

With the service stopped, use the same environment as Bonnyread for the CLI commands.

```fish
bonnyread backup /path/to/backup-directory
bonnyread backup restore --archive /path/to/physical-archive.tar.zst
bonnyread db export --directory /path/to/backup-directory --sanitised
bonnyread db import --archive /path/to/export-sanitised-reenter-secrets-20261215T000000Z.tar.zst --confirm-sanitised
```

Logical import accepts an export from the current catalog schema version or from an older version that this build ships as a migration. An older export is loaded into a temporary SQLite catalog at its own schema version, migrated forward with the normal migrations, and then imported. Exports from a newer or unrecognised schema version are refused. Upgrading an older export requires a SQLite target. The archive contains NDJSON catalog entities and explicit column names in dependency order. Atlas and River initialize their own metadata on the destination. Logical exports transfer database records, so media files and downloader state need their own transfer or reconciliation. The current installation path targets SQLite.

For a sanitised import, set `BONNYREAD_BOOTSTRAP_OWNER_USERNAME` to an enabled Owner from the imported catalog and `BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE` to a file with that Owner's new password before restart. Re-enter other user credentials and indexer settings after signing in. For encrypted logical uploads, set the matching `BONNYREAD_BACKUP_PASSPHRASE_FILE` on the server before uploading.
