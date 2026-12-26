//! The persisted offline snapshot (API-103): the last dashboard, queue and
//! job views the web UI fetched from a server, shown read-only while that
//! server is unreachable. One file per server in the app's configuration
//! directory, beside `profiles.json`. It holds library data, not secrets,
//! but is still written readable only by the user.

use std::{fs, path::PathBuf};

use uuid::Uuid;

use crate::{profiles::write_private, Error};

/// Larger snapshots are refused rather than truncated.
pub const MAX_SNAPSHOT: usize = 4 * 1024 * 1024;

pub struct SnapshotStore {
    dir: PathBuf,
}

impl SnapshotStore {
    pub fn new(config_dir: &std::path::Path) -> Self {
        Self {
            dir: config_dir.join("snapshots"),
        }
    }

    fn path(&self, server_id: Uuid) -> PathBuf {
        self.dir.join(format!("{server_id}.json"))
    }

    /// Stores the web UI's snapshot, which must be a JSON object.
    pub fn save(&self, server_id: Uuid, snapshot: &str) -> Result<(), Error> {
        if snapshot.len() > MAX_SNAPSHOT
            || !serde_json::from_str::<serde_json::Value>(snapshot).is_ok_and(|v| v.is_object())
        {
            return Err(Error::InvalidRequest);
        }
        write_private(&self.path(server_id), snapshot.as_bytes()).map_err(|_| Error::ProfileFile)
    }

    pub fn load(&self, server_id: Uuid) -> Result<Option<String>, Error> {
        match fs::read_to_string(self.path(server_id)) {
            Ok(data) if data.len() <= MAX_SNAPSHOT => Ok(Some(data)),
            Ok(_) => Ok(None),
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(_) => Err(Error::ProfileFile),
        }
    }

    /// Deletes a server's snapshot, as forgetting its profile does.
    pub fn remove(&self, server_id: Uuid) {
        let _ = fs::remove_file(self.path(server_id));
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn save_load_remove() {
        let dir = tempfile::tempdir().unwrap();
        let store = SnapshotStore::new(dir.path());
        let (a, b) = (Uuid::new_v4(), Uuid::new_v4());
        assert_eq!(store.load(a).unwrap(), None);
        store.save(a, r#"{"items":[]}"#).unwrap();
        assert_eq!(store.load(a).unwrap().as_deref(), Some(r#"{"items":[]}"#));
        assert_eq!(store.load(b).unwrap(), None);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(store.path(a)).unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o600);
        }
        assert_eq!(store.save(a, "[1]"), Err(Error::InvalidRequest));
        assert_eq!(store.save(a, "not json"), Err(Error::InvalidRequest));
        let big = format!(r#"{{"x":"{}"}}"#, "a".repeat(MAX_SNAPSHOT));
        assert_eq!(store.save(a, &big), Err(Error::InvalidRequest));
        store.remove(a);
        assert_eq!(store.load(a).unwrap(), None);
    }
}
