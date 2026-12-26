//! Server discovery (11-api-and-clients.md API-089): the local endpoint
//! first, then servers advertising `_bonnyread._tcp` on the LAN, then a
//! manual URL or a `bonnyread://pair` link (handled by the add-server
//! screen). The local candidate is authenticated by the endpoint's peer
//! check (API-095), so its URLs and fingerprint also refresh the local
//! profile. An mDNS answer is not authenticated: its fingerprint is shown
//! to the user before it is pinned, and the server ID is checked again
//! before any secret is sent (API-090).

use std::{collections::HashSet, net::IpAddr, time::Duration};

use bonnyread_local_pairing::{LocalPairing, Server};
use mdns_sd::{ServiceDaemon, ServiceEvent};
use serde::Serialize;
use uuid::Uuid;

use crate::{
    profiles::{ProfileStore, ServerProfile},
    service::LocalTarget,
    Error,
};

/// The DNS-SD service type of API-089.
pub const SERVICE_TYPE: &str = "_bonnyread._tcp.local.";

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Source {
    Local,
    Lan,
}

/// A discovered server, in API-089 order.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Candidate {
    pub source: Source,
    pub server_id: Uuid,
    pub name: String,
    pub urls: Vec<String>,
    pub cert_fingerprint: Option<String>,
}

/// The local server, when its endpoint answers as the expected account.
pub async fn local_candidate(local: &LocalTarget) -> Option<Candidate> {
    let server = local_server(local).await.ok()?;
    Some(Candidate {
        source: Source::Local,
        server_id: server.server_id,
        name: server.name.clone(),
        urls: server.local.http_urls.clone(),
        cert_fingerprint: server.local.cert_fingerprint.clone(),
    })
}

/// `/meta` of the local endpoint, after the server-end check (API-095).
pub async fn local_server(local: &LocalTarget) -> Result<Server, Error> {
    LocalPairing::new(local.endpoint.clone(), local.service_account()?, None)
        .map_err(Error::Pairing)?
        .probe()
        .await
        .map_err(Error::Pairing)
}

/// Brings the local profile's URLs and fingerprint in line with what the
/// local endpoint reports, for example after "Allow access from other
/// devices" changed (DEP-003). Returns the updated profile when it changed.
pub fn refresh_local_profile(
    profiles: &ProfileStore,
    server: &Server,
) -> Result<Option<ServerProfile>, Error> {
    let Some(mut profile) = profiles.get(server.server_id)? else {
        return Ok(None);
    };
    if !profile.local || server.local.http_urls.is_empty() {
        return Ok(None);
    }
    let fingerprint = server
        .local
        .cert_fingerprint
        .as_ref()
        .map(|f| f.to_ascii_lowercase());
    if profile.urls == server.local.http_urls && profile.cert_fingerprint == fingerprint {
        return Ok(None);
    }
    profile.urls = server.local.http_urls.clone();
    profile.cert_fingerprint = fingerprint;
    profiles.upsert(profile.clone())?;
    Ok(Some(profile))
}

/// Browses `_bonnyread._tcp` for `wait` and returns each server once.
pub async fn browse_lan(wait: Duration) -> Result<Vec<Candidate>, Error> {
    tokio::task::spawn_blocking(move || browse_blocking(wait))
        .await
        .map_err(|_| Error::Protocol)?
}

fn browse_blocking(wait: Duration) -> Result<Vec<Candidate>, Error> {
    let daemon = ServiceDaemon::new().map_err(|e| Error::Service(format!("mDNS: {e}")))?;
    let events = daemon
        .browse(SERVICE_TYPE)
        .map_err(|e| Error::Service(format!("mDNS: {e}")))?;
    let deadline = std::time::Instant::now() + wait;
    let mut found: Vec<Candidate> = Vec::new();
    while let Some(left) = deadline.checked_duration_since(std::time::Instant::now()) {
        match events.recv_timeout(left) {
            Ok(ServiceEvent::ServiceResolved(info)) => {
                let addresses: Vec<IpAddr> =
                    info.addresses.iter().map(|a| a.to_ip_addr()).collect();
                let txt = |key: &str| info.get_property_val_str(key).map(str::to_owned);
                if let Some(candidate) = candidate_from_txt(
                    &instance_name(&info.fullname),
                    &addresses,
                    info.port,
                    txt("id").as_deref(),
                    txt("fp").as_deref(),
                    txt("path").as_deref(),
                ) {
                    if let Some(existing) = found
                        .iter_mut()
                        .find(|c| c.server_id == candidate.server_id)
                    {
                        for url in candidate.urls {
                            if !existing.urls.contains(&url) {
                                existing.urls.push(url);
                            }
                        }
                    } else {
                        found.push(candidate);
                    }
                }
            }
            Ok(_) => {}
            Err(_) => break,
        }
    }
    let _ = daemon.stop_browse(SERVICE_TYPE);
    let _ = daemon.shutdown();
    Ok(found)
}

fn instance_name(fullname: &str) -> String {
    let name = fullname
        .strip_suffix(SERVICE_TYPE)
        .unwrap_or(fullname)
        .trim_end_matches('.');
    mdns_sd::instance_name_unescaped(name)
}

/// Builds a LAN candidate from a resolved advertisement. URLs are
/// `https://<ip>:<port><path>`, IPv4 first; the TXT `fp` must be 64 hex
/// digits and `id` a UUID, otherwise the answer is ignored.
pub fn candidate_from_txt(
    name: &str,
    addresses: &[IpAddr],
    port: u16,
    id: Option<&str>,
    fp: Option<&str>,
    path: Option<&str>,
) -> Option<Candidate> {
    let server_id = Uuid::parse_str(id?).ok()?;
    let fingerprint = fp?.to_ascii_lowercase();
    if fingerprint.len() != 64 || !fingerprint.bytes().all(|b| b.is_ascii_hexdigit()) || port == 0 {
        return None;
    }
    let path = match path.unwrap_or("/") {
        "/" | "" => String::new(),
        p if p.starts_with('/') && !p.contains(['?', '#', '\\']) => {
            p.trim_end_matches('/').to_owned()
        }
        _ => return None,
    };
    let mut ips: Vec<&IpAddr> = addresses
        .iter()
        .filter(|ip| !ip.is_loopback() && !ip.is_unspecified())
        .collect::<HashSet<_>>()
        .into_iter()
        .collect();
    ips.sort_by_key(|ip| (ip.is_ipv6(), ip.to_string()));
    let urls: Vec<String> = ips
        .into_iter()
        .filter_map(|ip| match ip {
            IpAddr::V4(v4) => Some(format!("https://{v4}:{port}{path}")),
            // Link-local IPv6 needs a zone the URL cannot carry portably.
            IpAddr::V6(v6) if (v6.segments()[0] & 0xffc0) != 0xfe80 => {
                Some(format!("https://[{v6}]:{port}{path}"))
            }
            IpAddr::V6(_) => None,
        })
        .collect();
    if urls.is_empty() {
        return None;
    }
    Some(Candidate {
        source: Source::Lan,
        server_id,
        name: name.to_owned(),
        urls,
        cert_fingerprint: Some(fingerprint),
    })
}

/// API-089 order: the local server, then LAN servers that are not the
/// local one.
pub async fn candidates(local: Option<&LocalTarget>, wait: Duration) -> Vec<Candidate> {
    let local = match local {
        Some(target) => local_candidate(target).await,
        None => None,
    };
    let lan = browse_lan(wait).await.unwrap_or_default();
    let mut out: Vec<Candidate> = local.into_iter().collect();
    for candidate in lan {
        if !out.iter().any(|c| c.server_id == candidate.server_id) {
            out.push(candidate);
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    const ID: &str = "1f0e4c5a-8a7d-4bb7-9a55-1fd0b3b4f6a1";
    const FP: &str = "ABababababababababababababababababababababababababababababababab";

    #[test]
    fn txt_builds_https_urls() {
        let addrs: Vec<IpAddr> = vec![
            "192.168.1.20".parse().unwrap(),
            "127.0.0.1".parse().unwrap(),
            "fe80::1".parse().unwrap(),
            "2001:db8::5".parse().unwrap(),
            "192.168.1.20".parse().unwrap(),
        ];
        let c = candidate_from_txt(
            "Bonnyread on desk",
            &addrs,
            7979,
            Some(ID),
            Some(FP),
            Some("/br/"),
        )
        .unwrap();
        assert_eq!(c.source, Source::Lan);
        assert_eq!(
            c.urls,
            vec![
                "https://192.168.1.20:7979/br",
                "https://[2001:db8::5]:7979/br"
            ]
        );
        assert_eq!(
            c.cert_fingerprint.as_deref(),
            Some(&*FP.to_ascii_lowercase())
        );
    }

    #[test]
    fn txt_rejects_bad_records() {
        let addrs: Vec<IpAddr> = vec!["192.168.1.20".parse().unwrap()];
        assert!(candidate_from_txt("x", &addrs, 7979, None, Some(FP), None).is_none());
        assert!(candidate_from_txt("x", &addrs, 7979, Some("nope"), Some(FP), None).is_none());
        assert!(candidate_from_txt("x", &addrs, 7979, Some(ID), Some("abcd"), None).is_none());
        assert!(candidate_from_txt("x", &addrs, 7979, Some(ID), None, None).is_none());
        assert!(
            candidate_from_txt("x", &addrs, 7979, Some(ID), Some(FP), Some("evil.example/"))
                .is_none()
        );
        let loopback: Vec<IpAddr> = vec!["127.0.0.1".parse().unwrap()];
        assert!(candidate_from_txt("x", &loopback, 7979, Some(ID), Some(FP), None).is_none());
    }

    #[test]
    fn instance_names_are_unescaped() {
        assert_eq!(
            instance_name("Bonnyread on desk._bonnyread._tcp.local."),
            "Bonnyread on desk"
        );
    }
}
