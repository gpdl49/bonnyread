//! Device credentials in the OS keychain (API-081): macOS Keychain, Windows
//! Credential Manager or Secret Service on Linux. Service
//! `dev.bonnyread.desktop`, account the server ID, as in
//! `bonnyread-local-pairing`.

use std::{collections::HashMap, sync::Mutex};

use bonnyread_local_pairing::KEYCHAIN_SERVICE;
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::Error;

pub fn credential_ref(server_id: Uuid) -> String {
    format!("{KEYCHAIN_SERVICE}/{server_id}")
}

pub trait CredentialStore: Send + Sync {
    fn get(&self, server_id: Uuid) -> Result<Option<Zeroizing<String>>, Error>;
    fn set(&self, server_id: Uuid, credential: &str) -> Result<(), Error>;
    fn delete(&self, server_id: Uuid) -> Result<(), Error>;
}

/// The OS keychain.
#[derive(Default)]
pub struct Keychain;

impl Keychain {
    fn entry(server_id: Uuid) -> Result<keyring::Entry, Error> {
        keyring::Entry::new(KEYCHAIN_SERVICE, &server_id.to_string()).map_err(|_| Error::Keychain)
    }
}

impl CredentialStore for Keychain {
    fn get(&self, server_id: Uuid) -> Result<Option<Zeroizing<String>>, Error> {
        match Self::entry(server_id)?.get_password() {
            Ok(secret) => Ok(Some(Zeroizing::new(secret))),
            Err(keyring::Error::NoEntry) => Ok(None),
            Err(_) => Err(Error::Keychain),
        }
    }

    fn set(&self, server_id: Uuid, credential: &str) -> Result<(), Error> {
        Self::entry(server_id)?
            .set_password(credential)
            .map_err(|_| Error::Keychain)
    }

    fn delete(&self, server_id: Uuid) -> Result<(), Error> {
        match Self::entry(server_id)?.delete_credential() {
            Ok(()) | Err(keyring::Error::NoEntry) => Ok(()),
            Err(_) => Err(Error::Keychain),
        }
    }
}

/// Process memory only, for headless runs without a keychain daemon.
#[derive(Default)]
pub struct MemoryStore(Mutex<HashMap<Uuid, Zeroizing<String>>>);

impl CredentialStore for MemoryStore {
    fn get(&self, server_id: Uuid) -> Result<Option<Zeroizing<String>>, Error> {
        Ok(self.0.lock().unwrap().get(&server_id).cloned())
    }

    fn set(&self, server_id: Uuid, credential: &str) -> Result<(), Error> {
        self.0
            .lock()
            .unwrap()
            .insert(server_id, Zeroizing::new(credential.to_owned()));
        Ok(())
    }

    fn delete(&self, server_id: Uuid) -> Result<(), Error> {
        self.0.lock().unwrap().remove(&server_id);
        Ok(())
    }
}
