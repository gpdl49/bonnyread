//! The native side of the Bonnyread desktop app, without any UI toolkit, so
//! it builds and tests headlessly on every desktop OS. The Tauri shell in
//! `desktop/app/src-tauri` exposes it to the webview as commands.

pub mod credentials;
pub mod discovery;
pub mod events;
pub mod firstrun;
pub mod lan;
pub mod links;
pub mod notify;
pub mod profiles;
pub mod service;
pub mod signin;
pub mod snapshot;
pub mod transport;

use bonnyread_local_pairing::PairingError;
use thiserror::Error;

pub use credentials::{CredentialStore, Keychain, MemoryStore};
pub use firstrun::{FirstRun, ServerSummary, Step};
pub use profiles::{ProfileStore, ServerProfile};
pub use service::{
    Elevation, FirewallState, LocalTarget, ServiceControl, ServiceInstall, ServiceState,
};
pub use signin::{OidcSignIn, PasswordStep, SignInTarget};
pub use snapshot::SnapshotStore;
pub use transport::{ApiResponse, Meta, NativeClient, OidcProvider};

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
    /// A sign-in the server refused, with its user-facing explanation.
    #[error("{detail}")]
    Refused { code: String, detail: String },
    #[error("The browser sign-in did not finish in time. Try again.")]
    SignInTimedOut,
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
    let target = signin::SignInTarget::find(urls, expected, cert_fingerprint).await?;
    let credential = transport::claim(
        &target.base,
        target.meta.server_id,
        cert_fingerprint,
        code,
        device_name,
    )
    .await?;
    target.save(profiles, credentials, &credential)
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
