//! `--check-lan`: "Allow access from other devices" end to end (DEP-003,
//! API-082, API-089). The Owner enrols TOTP in a web session (IAM-024),
//! turns LAN access on with the device credential, and the driver checks
//! the local endpoint's URLs and fingerprint, a pinned HTTPS request to the
//! LAN address, a wrong pin, the mDNS advertisement, the Windows firewall
//! rule through the helper, and turning it off again.

use std::time::Duration;

use bonnyread_desktop_core::{
    discovery, lan, CredentialStore, FirewallState, FirstRun, LocalTarget, NativeClient,
    ProfileStore, ServerProfile, ServiceControl, Step,
};
use ring::hmac;
use serde_json::Value;

use super::{check_owner, Args};

pub async fn check(
    args: &Args,
    first_run: &FirstRun,
    service: &ServiceControl,
    local: &LocalTarget,
    profiles: &ProfileStore,
    credentials: &dyn CredentialStore,
) -> Result<(), String> {
    let profile = profiles
        .local()
        .map_err(|e| e.to_string())?
        .ok_or("no local profile")?;
    let client = NativeClient::connect(&profile, credentials)
        .await
        .map_err(|e| e.to_string())?;

    let before = lan::status(&client).await.map_err(|e| e.to_string())?;
    if !before.available || before.enabled {
        return Err(format!("unexpected initial LAN access {before:?}"));
    }
    match lan::set(&client, true).await {
        Err(bonnyread_desktop_core::Error::Refused { code, .. }) if code == "totp_required" => {
            step!("LAN access without the Owner's TOTP is refused (IAM-024)")
        }
        other => return Err(format!("enabling without TOTP: {other:?}")),
    }
    enrol_totp(profile.urls.first().ok_or("no URL")?, args).await?;
    step!("the Owner enrolled TOTP in a web session");
    // Confirming TOTP bumps principal_version (IAM-016), which ends the
    // Owner's device credentials; the linked OS account pairs again.
    let profile = match first_run.begin().await.map_err(|e| e.to_string())? {
        Step::Paired(again) => again,
        _ => return Err("re-pairing after TOTP enrolment did not return a credential".into()),
    };
    let client = NativeClient::connect(&profile, credentials)
        .await
        .map_err(|e| e.to_string())?;

    let on = lan::set(&client, true).await.map_err(|e| e.to_string())?;
    let fingerprint = on.cert_fingerprint.clone().ok_or("no fingerprint")?;
    step!(
        "LAN access on: {:?}, fingerprint {fingerprint}, mDNS advertising {} {:?}",
        on.urls,
        on.advertising,
        on.advertise_error
    );
    if !on.enabled || fingerprint.len() != 64 {
        return Err(format!("unexpected LAN access {on:?}"));
    }

    // The local endpoint reports the new URLs and pin; the profile follows.
    let server = discovery::local_server(local)
        .await
        .map_err(|e| e.to_string())?;
    if server.local.cert_fingerprint.as_deref() != Some(fingerprint.as_str()) {
        return Err(format!("local meta fingerprint {:?}", server.local));
    }
    let refreshed = discovery::refresh_local_profile(profiles, &server)
        .map_err(|e| e.to_string())?
        .ok_or("the local profile was not refreshed")?;
    step!("local profile refreshed: {:?}", refreshed.urls);
    check_owner(&refreshed, credentials, &args.username).await?;

    // Pinned TLS: on loopback, and on each LAN address.
    let https: Vec<String> = std::iter::once(format!("https://127.0.0.1:{}", on.port))
        .chain(
            on.urls
                .iter()
                // IP addresses only: `.local` names need the OS responder.
                .filter(|u| u.starts_with("https://") && !u.contains(".local:"))
                .cloned(),
        )
        .collect();
    for url in &https {
        let mut pinned = refreshed.clone();
        pinned.urls = vec![url.clone()];
        check_owner(&pinned, credentials, &args.username).await?;
    }
    step!("pinned HTTPS answered at {https:?}");
    let mut wrong = refreshed.clone();
    wrong.urls = vec![https[0].clone()];
    wrong.cert_fingerprint = Some("00".repeat(32));
    if NativeClient::connect(&wrong, credentials).await.is_ok() {
        return Err("a wrong pin was accepted (API-082)".into());
    }
    step!("a wrong pin is refused");

    // DNS rebinding: a foreign Host is refused.
    let rebind = reqwest::Client::new()
        .get(format!("http://127.0.0.1:{}/api/v1/meta", on.port))
        .header("Host", "rebind.example")
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if rebind.status() != 421 {
        return Err(format!("foreign Host answered {}", rebind.status()));
    }
    step!("a foreign Host header gets 421 host_not_allowed");

    let seen = discovery::browse_lan(Duration::from_secs(6))
        .await
        .map_err(|e| e.to_string())?;
    match seen.iter().find(|c| c.server_id == server.server_id) {
        Some(c) if c.cert_fingerprint.as_deref() == Some(fingerprint.as_str()) => {
            step!("mDNS browse found the server: {:?}", c.urls)
        }
        Some(c) => return Err(format!("mDNS answer with the wrong fingerprint {c:?}")),
        // Runner networks may drop multicast; report without failing.
        None => step!(
            "WARNING: mDNS browse did not see the server ({} others)",
            seen.len()
        ),
    }

    let firewall = lan::reconcile_firewall(service, &on)
        .await
        .map_err(|e| e.to_string())?;
    let want_on = if cfg!(windows) {
        FirewallState::Present
    } else {
        FirewallState::NotNeeded
    };
    if firewall != want_on {
        return Err(format!("firewall after enabling: {firewall:?}"));
    }
    step!("firewall rule: {firewall:?}");

    let off = lan::set(&client_for(&refreshed, credentials).await?, false)
        .await
        .map_err(|e| e.to_string())?;
    if off.enabled || off.cert_fingerprint.is_some() {
        return Err(format!("unexpected LAN access after disabling {off:?}"));
    }
    let firewall = lan::reconcile_firewall(service, &off)
        .await
        .map_err(|e| e.to_string())?;
    let want_off = if cfg!(windows) {
        FirewallState::Absent
    } else {
        FirewallState::NotNeeded
    };
    if firewall != want_off {
        return Err(format!("firewall after disabling: {firewall:?}"));
    }
    let server = discovery::local_server(local)
        .await
        .map_err(|e| e.to_string())?;
    let back = discovery::refresh_local_profile(profiles, &server)
        .map_err(|e| e.to_string())?
        .ok_or("the local profile was not refreshed after disabling")?;
    if back.cert_fingerprint.is_some() || back.urls.len() != 1 {
        return Err(format!("profile after disabling {back:?}"));
    }
    check_owner(&back, credentials, &args.username).await?;
    step!(
        "LAN access off; firewall {firewall:?}; local profile back to {:?}",
        back.urls
    );
    Ok(())
}

async fn client_for(
    profile: &ServerProfile,
    credentials: &dyn CredentialStore,
) -> Result<NativeClient, String> {
    NativeClient::connect(profile, credentials)
        .await
        .map_err(|e| e.to_string())
}

/// Web sign-in and TOTP enrolment (session-only operations), as the
/// browser would do them, with the same-origin `Origin` header (IAM-009).
async fn enrol_totp(base: &str, args: &Args) -> Result<(), String> {
    let base = base.trim_end_matches('/');
    let http = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .map_err(|e| e.to_string())?;
    let login = http
        .post(format!("{base}/api/v1/auth/login"))
        .header("Origin", base)
        .header("Content-Type", "application/json")
        .body(
            serde_json::to_vec(
                &serde_json::json!({"username": args.username, "password": args.password}),
            )
            .map_err(|e| e.to_string())?,
        )
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if login.status() != 204 {
        return Err(format!("web sign-in returned {}", login.status()));
    }
    let cookie = login
        .headers()
        .get_all(reqwest::header::SET_COOKIE)
        .iter()
        .filter_map(|value| value.to_str().ok())
        .filter_map(|value| value.split(';').next())
        .find(|cookie| {
            matches!(cookie.split_once('='), Some(("__Host-br_session" | "br_session", value)) if !value.is_empty())
        })
        .ok_or("no session cookie")?
        .to_owned();
    let start = http
        .post(format!("{base}/api/v1/auth/totp/enrolment"))
        .header("Origin", base)
        .header("Cookie", &cookie)
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if start.status() != 201 {
        return Err(format!("TOTP enrolment returned {}", start.status()));
    }
    let body: Value = serde_json::from_slice(&start.bytes().await.map_err(|e| e.to_string())?)
        .map_err(|e| e.to_string())?;
    let secret = base32(body["secret"].as_str().ok_or("no secret")?)?;
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_err(|e| e.to_string())?
        .as_secs();
    let confirm = http
        .post(format!("{base}/api/v1/auth/totp/enrolment/confirm"))
        .header("Origin", base)
        .header("Cookie", &cookie)
        .header("Content-Type", "application/json")
        .body(
            serde_json::to_vec(&serde_json::json!({"code": totp(&secret, now / 30)}))
                .map_err(|e| e.to_string())?,
        )
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if confirm.status() != 200 {
        return Err(format!("TOTP confirmation returned {}", confirm.status()));
    }
    Ok(())
}

/// RFC 6238 with SHA-1, six digits.
fn totp(secret: &[u8], step: u64) -> String {
    let key = hmac::Key::new(hmac::HMAC_SHA1_FOR_LEGACY_USE_ONLY, secret);
    let mac = hmac::sign(&key, &step.to_be_bytes());
    let mac = mac.as_ref();
    let offset = (mac[mac.len() - 1] & 0x0f) as usize;
    let code = u32::from_be_bytes([
        mac[offset],
        mac[offset + 1],
        mac[offset + 2],
        mac[offset + 3],
    ]) & 0x7fff_ffff;
    format!("{:06}", code % 1_000_000)
}

fn base32(text: &str) -> Result<Vec<u8>, String> {
    let mut bits: u64 = 0;
    let mut count = 0;
    let mut out = Vec::new();
    for c in text.trim_end_matches('=').bytes() {
        let value = match c {
            b'A'..=b'Z' => c - b'A',
            b'a'..=b'z' => c - b'a',
            b'2'..=b'7' => c - b'2' + 26,
            _ => return Err("bad base32 secret".into()),
        };
        bits = (bits << 5) | u64::from(value);
        count += 5;
        if count >= 8 {
            count -= 8;
            out.push((bits >> count) as u8);
        }
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rfc6238_sha1_vector() {
        // RFC 6238 Appendix B, T = 59 s, eight digits 94287082.
        assert_eq!(totp(b"12345678901234567890", 1), "287082");
        assert_eq!(base32("GEZDGNBVGY3TQOJQ").unwrap(), b"1234567890");
    }
}
