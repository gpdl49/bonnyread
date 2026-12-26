//! E1.8 first run: detect or install the local service, pair over its local
//! endpoint, create the Owner and save the server profile (11-api-and-clients.md
//! F1, API-095..API-097, IAM-002).

use std::{sync::Arc, time::Duration};

use bonnyread_local_pairing::{
    BeginPairing, LocalPairing, PairedDevice, PairingError, PendingOwner, Server,
};
use serde::Serialize;
use tokio::time::{sleep, Instant};
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::{
    credentials::CredentialStore,
    profiles::{ProfileStore, ServerProfile},
    service::{LocalTarget, ServiceControl, ServiceInstall, ServiceState},
    Error,
};

/// How long a freshly started service may take to open its endpoint.
const ENDPOINT_WAIT: Duration = Duration::from_secs(60);

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ServerSummary {
    pub server_id: Uuid,
    pub name: String,
    pub version: String,
    pub setup_complete: bool,
    pub http_urls: Vec<String>,
}

impl From<&Server> for ServerSummary {
    fn from(server: &Server) -> Self {
        Self {
            server_id: server.server_id,
            name: server.name.clone(),
            version: server.version.clone(),
            setup_complete: server.setup_complete,
            http_urls: server.local.http_urls.clone(),
        }
    }
}

/// The outcome of [`FirstRun::begin`].
pub enum Step {
    /// No Owner exists: show the Owner form and keep the pending pairing.
    CreateOwner(PendingOwner),
    /// The OS account is not linked to a user: sign in normally (F4).
    SignIn(ServerSummary),
    /// Paired as the linked user; the profile is saved.
    Paired(ServerProfile),
}

pub struct FirstRun {
    pub service: ServiceControl,
    pub install: ServiceInstall,
    pub local: LocalTarget,
    pub profiles: Arc<ProfileStore>,
    pub credentials: Arc<dyn CredentialStore>,
    pub device_name: String,
}

impl FirstRun {
    /// Detects the service and, when `install` allows it, installs and
    /// starts it. Returns the state after any action.
    pub async fn ensure_service(&self, install: bool) -> Result<ServiceState, Error> {
        let mut state = self.service.status().await?;
        if state == ServiceState::NotInstalled {
            if !install {
                return Ok(state);
            }
            self.service.install(&self.install).await?;
            state = self.service.status().await?;
        }
        if state == ServiceState::Stopped {
            // An unprivileged `launchctl list` cannot see a LaunchDaemon, so
            // macOS may report a running system service as stopped. A
            // verified endpoint is the better witness.
            if self.endpoint_answers().await {
                return Ok(ServiceState::Running);
            }
            self.service.start().await?;
            state = self.service.status().await?;
            if state == ServiceState::Stopped && cfg!(target_os = "macos") {
                self.wait_for_endpoint().await?;
                state = ServiceState::Running;
            }
        }
        Ok(state)
    }

    async fn endpoint_answers(&self) -> bool {
        match self.pairing(None) {
            Ok(pairing) => pairing.probe().await.is_ok(),
            Err(_) => false,
        }
    }

    fn pairing(&self, expected: Option<Uuid>) -> Result<LocalPairing, Error> {
        LocalPairing::new(
            self.local.endpoint.clone(),
            self.local.service_account()?,
            expected,
        )
        .map_err(Error::Pairing)
    }

    /// Waits until the local endpoint answers, for a service that was just
    /// started. Identity failures end the wait at once.
    pub async fn wait_for_endpoint(&self) -> Result<(), Error> {
        let deadline = Instant::now() + ENDPOINT_WAIT;
        loop {
            // The account may appear only after installation.
            let result = match self.local.service_account() {
                Ok(account) => {
                    match LocalPairing::new(self.local.endpoint.clone(), account, None) {
                        Ok(pairing) => pairing.probe().await.map_err(Error::Pairing),
                        Err(err) => Err(Error::Pairing(err)),
                    }
                }
                Err(err) => Err(err),
            };
            match result {
                Ok(_) => return Ok(()),
                Err(Error::Pairing(
                    PairingError::Unavailable
                    | PairingError::Timeout
                    | PairingError::UnknownServiceAccount,
                )) if Instant::now() < deadline => sleep(Duration::from_millis(250)).await,
                Err(err) => return Err(err),
            }
        }
    }

    /// Starts local pairing. An existing local profile pins its server ID.
    pub async fn begin(&self) -> Result<Step, Error> {
        let pinned = self.profiles.local()?.map(|p| p.server_id);
        match self
            .pairing(pinned)?
            .begin(&self.device_name)
            .await
            .map_err(Error::Pairing)?
        {
            BeginPairing::CreateOwner(pending) => Ok(Step::CreateOwner(pending)),
            BeginPairing::SignIn(server) => Ok(Step::SignIn((&server).into())),
            BeginPairing::Paired(device) => {
                self.save(device).map(|(profile, _)| Step::Paired(profile))
            }
        }
    }

    /// Completes the Owner form. Returns the profile and any one-time
    /// recovery codes for display.
    pub async fn complete_owner(
        &self,
        pending: PendingOwner,
        username: &str,
        password: &str,
    ) -> Result<(ServerProfile, Vec<Zeroizing<String>>), Error> {
        let device = pending
            .complete(username, password, None)
            .await
            .map_err(Error::Pairing)?;
        self.save(device)
    }

    /// Saves the credential first, then the profile that references it.
    fn save(
        &self,
        mut device: PairedDevice,
    ) -> Result<(ServerProfile, Vec<Zeroizing<String>>), Error> {
        let store = self.credentials.clone();
        device
            .save_credential_with(|server_id, credential| {
                store
                    .set(server_id, credential)
                    .map_err(|_| PairingError::Keychain)
            })
            .map_err(Error::Pairing)?;
        let server = device.server();
        let mut profile = ServerProfile::new(
            server.server_id,
            server.name.clone(),
            server.local.http_urls.clone(),
            server.local.cert_fingerprint.clone(),
        );
        profile.local = true;
        self.profiles.upsert(profile.clone())?;
        self.profiles.set_active(profile.server_id)?;
        Ok((profile, device.take_recovery_codes()))
    }
}
