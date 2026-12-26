//! Native first-run pairing for the Bonnyread Tauri client.
#![cfg(any(target_os = "linux", target_os = "macos", windows))]

#[cfg(test)]
mod go_interop;
#[cfg_attr(unix, path = "platform/unix.rs")]
#[cfg_attr(windows, path = "platform/windows.rs")]
mod platform;
mod transport;

/// The expected service account: a UID on Unix, a SID string on Windows.
pub use platform::{current_account, service_account, ServiceId};

use std::path::PathBuf;

use serde::{Deserialize, Serialize};
use thiserror::Error;
use transport::Connection;
use uuid::Uuid;
use zeroize::Zeroizing;

/// The keychain service name; the account is the server ID (API-081).
pub const KEYCHAIN_SERVICE: &str = "dev.bonnyread.desktop";

const META: &str = "/api/v1/meta";
const PAIR: &str = "/api/v1/local/pair";
const COMPLETE: &str = "/api/v1/local/pair/complete";

#[derive(Debug, Error, PartialEq, Eq)]
pub enum PairingError {
    #[error("Use an absolute local socket path or a local named pipe (\\\\.\\pipe\\name).")]
    InvalidEndpoint,
    #[error("The Bonnyread service account could not be resolved.")]
    UnknownServiceAccount,
    #[error("The Bonnyread service socket is unavailable.")]
    Unavailable,
    #[error("The socket peer could not be verified as the configured Bonnyread service account.")]
    UnverifiedPeer,
    #[error("The Bonnyread server identity does not match.")]
    ServerMismatch,
    #[error("The local pairing request timed out.")]
    Timeout,
    #[error("The local service returned an invalid pairing response.")]
    Protocol,
    #[error("The local service rejected pairing (HTTP {0}).")]
    Rejected(u16),
    #[error("This OS account may not pair with the local Bonnyread service.")]
    PeerNotAllowed,
    #[error("The pairing input is invalid or too large.")]
    InvalidInput,
    #[error("The device credential could not be saved to the OS keychain.")]
    Keychain,
}

/// Native-side settings from trusted service configuration. Resolve the service
/// account (UID or SID) independently of the endpoint and of any response it
/// sends, for example with [`service_account`].
#[derive(Clone)]
pub struct LocalPairing {
    socket: PathBuf,
    service: ServiceId,
    expected_server_id: Option<Uuid>,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Server {
    pub server_id: Uuid,
    pub name: String,
    pub version: String,
    pub api_version: String,
    pub min_client_api_version: String,
    pub setup_complete: bool,
    pub local: LocalAddresses,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LocalAddresses {
    /// Discovery metadata for the native profile. Pairing never uses these URLs.
    pub http_urls: Vec<String>,
    pub cert_fingerprint: Option<String>,
}

#[derive(Serialize)]
struct Device<'a> {
    name: &'a str,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct PairResponse {
    step: Option<String>,
    pairing_id: Option<Zeroizing<String>>,
    device_credential: Option<Zeroizing<String>>,
    #[serde(default)]
    recovery_codes: Vec<Zeroizing<String>>,
}

pub enum BeginPairing {
    CreateOwner(PendingOwner),
    SignIn(Server),
    Paired(PairedDevice),
}

pub struct PendingOwner {
    endpoint: LocalPairing,
    server: Server,
    pairing_id: Zeroizing<String>,
    device_name: String,
}

impl PendingOwner {
    pub fn server(&self) -> &Server {
        &self.server
    }

    /// Consumes the pending authorization. A rejected or interrupted attempt
    /// requires a new begin because the server may have already consumed it.
    pub async fn complete(
        self,
        username: &str,
        password: &str,
        totp: Option<TotpEnrollment<'_>>,
    ) -> Result<PairedDevice, PairingError> {
        #[derive(Serialize)]
        #[serde(rename_all = "camelCase")]
        struct Complete<'a> {
            pairing_id: &'a str,
            username: &'a str,
            password: &'a str,
            #[serde(skip_serializing_if = "Option::is_none")]
            totp: Option<TotpEnrollment<'a>>,
            device: Device<'a>,
        }

        // The form may be open for minutes. Recheck both identities on the
        // exact connection that will carry the password and pairing ID.
        let (mut conn, server) = self
            .endpoint
            .verified_connection(Some(self.server.server_id))
            .await?;
        let response: PairResponse = conn
            .post(
                COMPLETE,
                &Complete {
                    pairing_id: &self.pairing_id,
                    username,
                    password,
                    totp,
                    device: Device {
                        name: &self.device_name,
                    },
                },
            )
            .await?;
        if response.step.is_some() || response.pairing_id.is_some() {
            return Err(PairingError::Protocol);
        }
        paired_device(server, response.device_credential, response.recovery_codes)
    }
}

/// An optional authenticator enrollment, provided by the native setup flow.
#[derive(Serialize)]
pub struct TotpEnrollment<'a> {
    pub secret: &'a str,
    pub code: &'a str,
}

pub struct PairedDevice {
    server: Server,
    credential: Option<Zeroizing<String>>,
    recovery_codes: Vec<Zeroizing<String>>,
}

impl PairedDevice {
    pub fn server(&self) -> &Server {
        &self.server
    }

    /// Run on a native blocking thread. On failure the credential stays in this
    /// object for another keychain attempt without replaying a pairing request.
    /// The keychain reference is service "dev.bonnyread.desktop", account server ID.
    pub fn save_credential(&mut self) -> Result<(), PairingError> {
        self.save_credential_with(|server_id, credential| {
            keyring::Entry::new(KEYCHAIN_SERVICE, &server_id.to_string())
                .and_then(|entry| entry.set_password(credential))
                .map_err(|_| PairingError::Keychain)
        })
    }

    /// Hands the credential to another store, such as a native transport's
    /// in-memory store in headless tests. The credential is dropped only
    /// after `store` succeeds.
    pub fn save_credential_with(
        &mut self,
        store: impl FnOnce(Uuid, &str) -> Result<(), PairingError>,
    ) -> Result<(), PairingError> {
        if let Some(credential) = &self.credential {
            store(self.server.server_id, credential)?;
            self.credential = None;
        }
        Ok(())
    }

    /// Take the one-time recovery codes for deliberate display to the Owner.
    pub fn take_recovery_codes(&mut self) -> Vec<Zeroizing<String>> {
        std::mem::take(&mut self.recovery_codes)
    }
}

impl LocalPairing {
    /// `endpoint` is the socket pathname on Unix or the pipe name on
    /// Windows. Supply the pinned server ID when pairing with an existing
    /// profile.
    pub fn new(
        endpoint: PathBuf,
        service: ServiceId,
        expected_server_id: Option<Uuid>,
    ) -> Result<Self, PairingError> {
        platform::check_path(&endpoint)?;
        Ok(Self {
            socket: endpoint,
            service,
            expected_server_id,
        })
    }

    pub async fn begin(&self, device_name: &str) -> Result<BeginPairing, PairingError> {
        if device_name.len() > 64
            || device_name.trim().is_empty()
            || device_name.chars().any(char::is_control)
        {
            return Err(PairingError::InvalidInput);
        }
        #[derive(Serialize)]
        struct Begin<'a> {
            device: Device<'a>,
        }
        let (mut conn, server) = self.verified_connection(self.expected_server_id).await?;
        let response: PairResponse = conn
            .post(
                PAIR,
                &Begin {
                    device: Device { name: device_name },
                },
            )
            .await?;
        match (response.step.as_deref(), response.pairing_id) {
            (Some("create-owner"), Some(pairing_id))
                if !pairing_id.is_empty()
                    && response.device_credential.is_none()
                    && response.recovery_codes.is_empty() =>
            {
                Ok(BeginPairing::CreateOwner(PendingOwner {
                    endpoint: self.clone(),
                    server,
                    pairing_id,
                    device_name: device_name.into(),
                }))
            }
            (Some("sign-in"), None)
                if response.device_credential.is_none() && response.recovery_codes.is_empty() =>
            {
                Ok(BeginPairing::SignIn(server))
            }
            (None, None) if response.recovery_codes.is_empty() => Ok(BeginPairing::Paired(
                paired_device(server, response.device_credential, response.recovery_codes)?,
            )),
            _ => Err(PairingError::Protocol),
        }
    }

    /// Reads `/api/v1/meta` after verifying the server end, without
    /// pairing. Use it to detect a running service.
    pub async fn probe(&self) -> Result<Server, PairingError> {
        self.verified_connection(self.expected_server_id)
            .await
            .map(|(_, server)| server)
    }

    async fn verified_connection(
        &self,
        expected_server_id: Option<Uuid>,
    ) -> Result<(Connection, Server), PairingError> {
        let mut conn = Connection::connect(&self.socket, &self.service).await?;
        let server: Server = conn.get(META).await?;
        if server.server_id.is_nil() {
            return Err(PairingError::Protocol);
        }
        if expected_server_id.is_some_and(|expected| expected != server.server_id) {
            return Err(PairingError::ServerMismatch);
        }
        Ok((conn, server))
    }
}

fn paired_device(
    mut server: Server,
    credential: Option<Zeroizing<String>>,
    recovery_codes: Vec<Zeroizing<String>>,
) -> Result<PairedDevice, PairingError> {
    let credential = credential
        .filter(|token| {
            token.strip_prefix("brd_").is_some_and(|secret| {
                !secret.is_empty()
                    && secret
                        .bytes()
                        .all(|ch| ch.is_ascii_alphanumeric() || ch == b'-' || ch == b'_')
            })
        })
        .ok_or(PairingError::Protocol)?;
    server.setup_complete = true;
    Ok(PairedDevice {
        server,
        credential: Some(credential),
        recovery_codes,
    })
}
