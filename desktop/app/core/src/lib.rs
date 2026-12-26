//! The native side of the Bonnyread desktop app, without any UI toolkit, so
//! it builds and tests headlessly on every desktop OS. The Tauri shell in
//! `desktop/app/src-tauri` exposes it to the webview as commands.

pub mod credentials;
pub mod events;
pub mod firstrun;
pub mod links;
pub mod notify;
pub mod profiles;
pub mod service;
pub mod transport;

use bonnyread_local_pairing::PairingError;
use thiserror::Error;

pub use credentials::{CredentialStore, Keychain, MemoryStore};
pub use firstrun::{FirstRun, ServerSummary, Step};
pub use profiles::{ProfileStore, ServerProfile};
pub use service::{Elevation, LocalTarget, ServiceControl, ServiceInstall, ServiceState};
pub use transport::{ApiResponse, Meta, NativeClient};

#[derive(Debug, Error, PartialEq, Eq)]
pub enum Error {
    #[error(transparent)]
    Pairing(PairingError),
    #[error("{0}")]
    Service(String),
    #[error("The server profile file could not be read or written.")]
    ProfileFile,
    #[error("There is no such server profile.")]
    UnknownProfile,
    #[error("The OS keychain could not be used.")]
    Keychain,
    #[error("No device credential is stored for this server; pair it again.")]
    NoCredential,
    #[error("Enter an http or https server URL.")]
    InvalidUrl,
    #[error("None of the server's addresses answered.")]
    Unreachable,
    #[error("A different Bonnyread server answered at this address.")]
    ServerMismatch,
    #[error("The server's certificate does not match the pinned key.")]
    Pinning,
    #[error("This server runs version {0}, which this app cannot display. Open it in the browser instead.")]
    IncompatibleServer(String),
    #[error("The server rejected the request (HTTP {0}).")]
    Rejected(u16),
    #[error("The server sent an invalid response.")]
    Protocol,
    #[error("The request is not allowed through the native transport.")]
    InvalidRequest,
}

/// Adds a remote server by URL and pairing code (API-089 manual URL,
/// API-099, flow F3). With a `bonnyread://pair` link, `urls` and `expected`
/// come from the link. URLs are tried in order; the server must report the
/// expected ID before the secret is sent. The profile is saved only after
/// the credential is in the keychain.
pub async fn add_remote_profile(
    profiles: &ProfileStore,
    credentials: &dyn CredentialStore,
    urls: &[String],
    expected: Option<uuid::Uuid>,
    cert_fingerprint: Option<&str>,
    code: &str,
    device_name: &str,
) -> Result<ServerProfile, Error> {
    let mut last = Error::InvalidUrl;
    let mut found = None;
    for url in urls {
        match transport::probe(url, cert_fingerprint).await {
            Ok((base, meta)) => {
                if expected.is_some_and(|id| id != meta.server_id) {
                    return Err(Error::ServerMismatch);
                }
                found = Some((base, meta));
                break;
            }
            Err(err @ Error::Pinning) => return Err(err),
            Err(err) => last = err,
        }
    }
    let (base, meta) = found.ok_or(last)?;
    transport::check_version(&meta)?;
    let credential =
        transport::claim(&base, meta.server_id, cert_fingerprint, code, device_name).await?;
    credentials.set(meta.server_id, &credential)?;
    // Keep the given order; earlier addresses of a re-paired server follow.
    let mut ordered: Vec<String> = Vec::new();
    for url in urls.iter().cloned().chain(
        profiles
            .get(meta.server_id)?
            .into_iter()
            .flat_map(|p| p.urls),
    ) {
        let normalised = transport::normalise_url(&url).unwrap_or(url);
        if !ordered.contains(&normalised) {
            ordered.push(normalised);
        }
    }
    let profile = ServerProfile::new(
        meta.server_id,
        meta.name,
        ordered,
        cert_fingerprint.map(str::to_owned),
    );
    profiles.upsert(profile.clone())?;
    profiles.set_active(profile.server_id)?;
    let _ = base;
    Ok(profile)
}

/// Removes a profile and its keychain entry (API-088).
pub fn remove_profile(
    profiles: &ProfileStore,
    credentials: &dyn CredentialStore,
    server_id: uuid::Uuid,
) -> Result<(), Error> {
    credentials.delete(server_id)?;
    profiles.remove(server_id)?;
    Ok(())
}
