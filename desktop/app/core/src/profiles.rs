//! Server profiles (11-api-and-clients.md, "Server profile", API-088).
//!
//! The profile file holds no secret. `credentialRef` names the OS keychain
//! entry that holds the device credential (API-081).

use std::{
    fs,
    io::Write,
    path::{Path, PathBuf},
    time::{SystemTime, UNIX_EPOCH},
};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::{credentials::credential_ref, Error};

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ServerProfile {
    pub server_id: Uuid,
    pub name: String,
    /// Tried in order (loopback, LAN, remote), API-090.
    pub urls: Vec<String>,
    /// Hex SHA-256 of the server's SPKI, API-082.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cert_fingerprint: Option<String>,
    pub credential_ref: String,
    /// Unix seconds of the last verified connection.
    #[serde(default)]
    pub last_seen: u64,
    /// True for the profile paired over this machine's local endpoint.
    #[serde(default)]
    pub local: bool,
}

impl ServerProfile {
    pub fn new(
        server_id: Uuid,
        name: String,
        urls: Vec<String>,
        cert_fingerprint: Option<String>,
    ) -> Self {
        Self {
            server_id,
            name,
            urls,
            cert_fingerprint,
            credential_ref: credential_ref(server_id),
            last_seen: now(),
            local: false,
        }
    }
}

#[derive(Default, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ProfileFile {
    #[serde(default)]
    active: Option<Uuid>,
    #[serde(default)]
    profiles: Vec<ServerProfile>,
}

/// A JSON file in the app's configuration directory.
pub struct ProfileStore {
    path: PathBuf,
}

impl ProfileStore {
    pub fn new(dir: &Path) -> Self {
        Self {
            path: dir.join("profiles.json"),
        }
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    fn load(&self) -> Result<ProfileFile, Error> {
        match fs::read(&self.path) {
            Ok(data) => serde_json::from_slice(&data).map_err(|_| Error::ProfileFile),
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(ProfileFile::default()),
            Err(_) => Err(Error::ProfileFile),
        }
    }

    fn store(&self, file: &ProfileFile) -> Result<(), Error> {
        let data = serde_json::to_vec_pretty(file).map_err(|_| Error::ProfileFile)?;
        write_private(&self.path, &data).map_err(|_| Error::ProfileFile)
    }

    pub fn list(&self) -> Result<Vec<ServerProfile>, Error> {
        Ok(self.load()?.profiles)
    }

    pub fn get(&self, server_id: Uuid) -> Result<Option<ServerProfile>, Error> {
        Ok(self.list()?.into_iter().find(|p| p.server_id == server_id))
    }

    pub fn local(&self) -> Result<Option<ServerProfile>, Error> {
        Ok(self.list()?.into_iter().find(|p| p.local))
    }

    pub fn active(&self) -> Result<Option<ServerProfile>, Error> {
        let file = self.load()?;
        Ok(file
            .active
            .and_then(|id| file.profiles.into_iter().find(|p| p.server_id == id)))
    }

    /// Inserts or replaces the profile with the same server ID.
    pub fn upsert(&self, profile: ServerProfile) -> Result<(), Error> {
        let mut file = self.load()?;
        if profile.local {
            // One machine has one local service.
            for other in &mut file.profiles {
                other.local = false;
            }
        }
        match file
            .profiles
            .iter_mut()
            .find(|p| p.server_id == profile.server_id)
        {
            Some(existing) => *existing = profile,
            None => file.profiles.push(profile),
        }
        self.store(&file)
    }

    pub fn set_active(&self, server_id: Uuid) -> Result<(), Error> {
        let mut file = self.load()?;
        if !file.profiles.iter().any(|p| p.server_id == server_id) {
            return Err(Error::UnknownProfile);
        }
        file.active = Some(server_id);
        self.store(&file)
    }

    pub fn touch(&self, server_id: Uuid) -> Result<(), Error> {
        let mut file = self.load()?;
        if let Some(profile) = file.profiles.iter_mut().find(|p| p.server_id == server_id) {
            profile.last_seen = now();
            self.store(&file)?;
        }
        Ok(())
    }

    /// Removes the profile. The caller deletes its keychain entry.
    pub fn remove(&self, server_id: Uuid) -> Result<Option<ServerProfile>, Error> {
        let mut file = self.load()?;
        let index = file.profiles.iter().position(|p| p.server_id == server_id);
        let removed = index.map(|i| file.profiles.remove(i));
        if file.active == Some(server_id) {
            file.active = file.profiles.first().map(|p| p.server_id);
        }
        self.store(&file)?;
        Ok(removed)
    }
}

/// Writes a sibling file readable only by the user (mode 0600 on Unix) and
/// renames it over `path`, so a crash never leaves a torn file.
pub(crate) fn write_private(path: &Path, data: &[u8]) -> std::io::Result<()> {
    let dir = path
        .parent()
        .ok_or_else(|| std::io::Error::from(std::io::ErrorKind::InvalidInput))?;
    fs::create_dir_all(dir)?;
    let temp = dir.join(format!(".write-{}.tmp", Uuid::new_v4()));
    let result = (|| {
        let mut options = fs::OpenOptions::new();
        options.write(true).create_new(true);
        #[cfg(unix)]
        std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
        let mut out = options.open(&temp)?;
        out.write_all(data)?;
        out.sync_all()?;
        fs::rename(&temp, path)
    })();
    if result.is_err() {
        let _ = fs::remove_file(&temp);
    }
    result
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn upsert_activate_remove() {
        let dir = tempfile::tempdir().unwrap();
        let store = ProfileStore::new(dir.path());
        assert!(store.list().unwrap().is_empty());
        assert!(store.active().unwrap().is_none());

        let a = Uuid::new_v4();
        let b = Uuid::new_v4();
        let mut local =
            ServerProfile::new(a, "Home".into(), vec!["http://127.0.0.1:7979".into()], None);
        local.local = true;
        store.upsert(local.clone()).unwrap();
        store
            .upsert(ServerProfile::new(
                b,
                "Remote".into(),
                vec!["https://media.example".into()],
                Some("ab".into()),
            ))
            .unwrap();
        assert_eq!(store.set_active(Uuid::new_v4()), Err(Error::UnknownProfile));
        store.set_active(b).unwrap();
        assert_eq!(store.active().unwrap().unwrap().server_id, b);
        assert_eq!(store.local().unwrap().unwrap(), local);
        assert_eq!(local.credential_ref, format!("dev.bonnyread.desktop/{a}"));

        // A second local profile replaces the local flag.
        let mut renamed = local.clone();
        renamed.name = "Renamed".into();
        store.upsert(renamed).unwrap();
        assert_eq!(store.list().unwrap().len(), 2);
        assert_eq!(store.get(a).unwrap().unwrap().name, "Renamed");

        assert!(store.remove(b).unwrap().is_some());
        assert_eq!(store.active().unwrap().unwrap().server_id, a);
        let raw = fs::read_to_string(store.path()).unwrap();
        assert!(!raw.contains("brd_"));
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            assert_eq!(
                fs::metadata(store.path()).unwrap().permissions().mode() & 0o777,
                0o600
            );
        }
    }

    #[test]
    fn corrupt_file_is_an_error() {
        let dir = tempfile::tempdir().unwrap();
        let store = ProfileStore::new(dir.path());
        fs::write(store.path(), b"{").unwrap();
        assert_eq!(store.list(), Err(Error::ProfileFile));
    }
}
