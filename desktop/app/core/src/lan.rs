//! "Allow access from other devices" on the desktop (13-deployment.md
//! DEP-003). The core switches its own listener; the app adds or removes
//! the Windows firewall rule through the elevated helper, because the
//! service account cannot change firewall rules, and refreshes the local
//! profile's URLs and fingerprint from the local endpoint.

use serde::{Deserialize, Serialize};

use crate::{
    service::{FirewallState, ServiceControl},
    transport::NativeClient,
    Error,
};

/// `GET /api/v1/system/lan-access`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LanAccess {
    pub available: bool,
    pub enabled: bool,
    pub port: u16,
    pub urls: Vec<String>,
    #[serde(default)]
    pub cert_fingerprint: Option<String>,
    pub advertising: bool,
    #[serde(default)]
    pub advertise_error: Option<String>,
    pub firewall_rule_name: String,
}

pub async fn status(client: &NativeClient) -> Result<LanAccess, Error> {
    let response = client
        .request("GET", "/api/v1/system/lan-access", &[], Vec::new())
        .await?;
    if response.status != 200 {
        return Err(Error::Rejected(response.status));
    }
    serde_json::from_slice(&response.body).map_err(|_| Error::Protocol)
}

/// Turns LAN access on or off with the caller's credential (an Owner with
/// TOTP, enforced by the server).
pub async fn set(client: &NativeClient, enabled: bool) -> Result<LanAccess, Error> {
    let body = serde_json::to_vec(&serde_json::json!({ "enabled": enabled }))
        .map_err(|_| Error::Protocol)?;
    let response = client
        .request(
            "PUT",
            "/api/v1/system/lan-access",
            &[("content-type".into(), "application/json".into())],
            body,
        )
        .await?;
    if response.status != 200 {
        #[derive(Deserialize)]
        struct Problem {
            code: Option<String>,
            detail: Option<String>,
        }
        if let Ok(Problem {
            code: Some(code),
            detail,
        }) = serde_json::from_slice::<Problem>(&response.body)
        {
            return Err(Error::Refused {
                detail: detail.unwrap_or_else(|| code.clone()),
                code,
            });
        }
        return Err(Error::Rejected(response.status));
    }
    serde_json::from_slice(&response.body).map_err(|_| Error::Protocol)
}

/// Makes the firewall rule match the LAN access state: added while LAN
/// access is on, removed when it is off. Only Windows has a rule; the
/// change runs the core's `firewall` helper with the service elevation.
pub async fn reconcile_firewall(
    control: &ServiceControl,
    access: &LanAccess,
) -> Result<FirewallState, Error> {
    let state = control.firewall_status().await?;
    let want = access.available && access.enabled;
    match (state, want) {
        (FirewallState::NotNeeded, _)
        | (FirewallState::Present, true)
        | (FirewallState::Absent, false) => Ok(state),
        (_, allow) => {
            control.firewall_apply(allow, access.port).await?;
            control.firewall_status().await
        }
    }
}
