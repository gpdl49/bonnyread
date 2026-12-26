//! Native sign-in to a remote server (API-102): password (with the TOTP
//! step) or OIDC in the system browser, both ending in a device credential
//! that goes straight to the keychain. The OIDC redirect is a loopback
//! listener on 127.0.0.1 (RFC 8252 §7.3), so it works without the
//! `bonnyread://` scheme being registered; PKCE binds the exchange code to
//! this app instance.

use std::time::Duration;

use base64::{engine::general_purpose::URL_SAFE_NO_PAD as B64URL, Engine};
use ring::{
    digest::{digest, SHA256},
    rand::{SecureRandom, SystemRandom},
};
use serde::Deserialize;
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
    time::{timeout, Instant},
};
use url::Url;
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::{
    credentials::CredentialStore,
    profiles::{ProfileStore, ServerProfile},
    transport::{self, Meta, REQUEST_TIMEOUT, URL_TIMEOUT},
    Error,
};

/// How long the loopback listener waits for the browser. The server's OIDC
/// state cookie lives ten minutes.
pub const OIDC_WAIT: Duration = Duration::from_secs(600);
const MAX_REQUEST: usize = 8 * 1024;

/// A server whose identity and version were checked, ready for sign-in.
#[derive(Clone, Debug)]
pub struct SignInTarget {
    pub base: Url,
    pub meta: Meta,
    pub urls: Vec<String>,
    pub fingerprint: Option<String>,
    /// The server on this computer, reached over its local HTTP address
    /// by an OS account that is not linked to a user (flow F4).
    pub local: bool,
}

impl SignInTarget {
    /// Tries the URLs in order (API-089); a pin mismatch stops the search
    /// (API-082) and `expected` must match the server's ID (API-090).
    pub async fn find(
        urls: &[String],
        expected: Option<Uuid>,
        fingerprint: Option<&str>,
    ) -> Result<Self, Error> {
        let mut last = Error::InvalidUrl;
        for url in urls {
            match transport::probe(url, fingerprint).await {
                Ok((base, meta)) => {
                    if expected.is_some_and(|id| id != meta.server_id) {
                        return Err(Error::ServerMismatch);
                    }
                    transport::check_version(&meta)?;
                    return Ok(Self {
                        base,
                        meta,
                        urls: urls.to_vec(),
                        fingerprint: fingerprint.map(str::to_owned),
                        local: false,
                    });
                }
                Err(err @ Error::Pinning) => return Err(err),
                Err(err) => last = err,
            }
        }
        Err(last)
    }

    /// Rechecks the server's identity right before a secret is sent.
    async fn client(&self) -> Result<reqwest::Client, Error> {
        let http = transport::http_client(self.fingerprint.as_deref())?;
        let meta = timeout(URL_TIMEOUT, transport::fetch_meta(&http, &self.base))
            .await
            .map_err(|_| Error::Unreachable)??;
        if meta.server_id != self.meta.server_id {
            return Err(Error::ServerMismatch);
        }
        Ok(http)
    }

    async fn post(&self, path: &str, body: serde_json::Value) -> Result<Reply, Error> {
        let http = self.client().await?;
        let response = http
            .post(self.base.join(path).map_err(|_| Error::InvalidRequest)?)
            .header("content-type", "application/json")
            .body(serde_json::to_vec(&body).map_err(|_| Error::InvalidRequest)?)
            .timeout(REQUEST_TIMEOUT)
            .send()
            .await
            .map_err(|_| Error::Unreachable)?;
        let status = response.status().as_u16();
        let body = response
            .bytes()
            .await
            .map_err(|_| Error::Protocol)?
            .to_vec();
        if status >= 400 {
            return Err(refusal(status, &body));
        }
        Ok(Reply { status, body })
    }

    /// Saves the credential, then the profile (API-088), and makes it
    /// active.
    pub fn save(
        &self,
        profiles: &ProfileStore,
        credentials: &dyn CredentialStore,
        credential: &str,
    ) -> Result<ServerProfile, Error> {
        if !credential.starts_with("brd_") {
            return Err(Error::Protocol);
        }
        credentials.set(self.meta.server_id, credential)?;
        // Keep the given order; earlier addresses of a known server follow,
        // and a known local server stays local.
        let existing = profiles.get(self.meta.server_id)?;
        let local = self.local || existing.as_ref().is_some_and(|p| p.local);
        let mut ordered: Vec<String> = Vec::new();
        for url in self
            .urls
            .iter()
            .cloned()
            .chain(existing.into_iter().flat_map(|p| p.urls))
        {
            let normalised = transport::normalise_url(&url).unwrap_or(url);
            if !ordered.contains(&normalised) {
                ordered.push(normalised);
            }
        }
        let mut profile = ServerProfile::new(
            self.meta.server_id,
            self.meta.name.clone(),
            ordered,
            self.fingerprint.clone(),
        );
        profile.local = local;
        profiles.upsert(profile.clone())?;
        profiles.set_active(profile.server_id)?;
        Ok(profile)
    }
}

struct Reply {
    status: u16,
    body: Vec<u8>,
}

/// A server problem document's `detail` is written for users (API-012).
fn refusal(status: u16, body: &[u8]) -> Error {
    #[derive(Deserialize)]
    struct Problem {
        code: Option<String>,
        detail: Option<String>,
    }
    match serde_json::from_slice::<Problem>(body) {
        Ok(Problem {
            code: Some(code),
            detail: Some(detail),
        }) if !detail.is_empty() && detail.len() <= 512 => Error::Refused { code, detail },
        _ => Error::Rejected(status),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Claimed {
    device_credential: Zeroizing<String>,
}

fn device_credential(body: &[u8]) -> Result<Zeroizing<String>, Error> {
    let claimed: Claimed = serde_json::from_slice(body).map_err(|_| Error::Protocol)?;
    if !claimed.device_credential.starts_with("brd_") {
        return Err(Error::Protocol);
    }
    Ok(claimed.device_credential)
}

/// The outcome of a native password sign-in.
pub enum PasswordStep {
    Device(Zeroizing<String>),
    /// The account has TOTP: complete it with [`totp`].
    Totp {
        challenge: Zeroizing<String>,
    },
}

pub async fn password(
    target: &SignInTarget,
    username: &str,
    password: &str,
    device_name: &str,
) -> Result<PasswordStep, Error> {
    let reply = target
        .post(
            "api/v1/auth/login",
            serde_json::json!({
                "username": username, "password": password,
                "client": "native", "device": { "name": device_name },
            }),
        )
        .await?;
    #[derive(Deserialize)]
    #[serde(rename_all = "camelCase")]
    struct Step {
        step: String,
        challenge: Option<Zeroizing<String>>,
        device_credential: Option<Zeroizing<String>>,
    }
    if reply.status != 200 {
        return Err(Error::Protocol);
    }
    let step: Step = serde_json::from_slice(&reply.body).map_err(|_| Error::Protocol)?;
    match (step.step.as_str(), step.challenge, step.device_credential) {
        ("device", _, Some(credential)) if credential.starts_with("brd_") => {
            Ok(PasswordStep::Device(credential))
        }
        ("totp", Some(challenge), _) => Ok(PasswordStep::Totp { challenge }),
        _ => Err(Error::Protocol),
    }
}

/// Completes the TOTP step with a code or, when `recovery` is set, a
/// recovery code.
pub async fn totp(
    target: &SignInTarget,
    challenge: &str,
    code: &str,
    recovery: bool,
    device_name: &str,
) -> Result<Zeroizing<String>, Error> {
    let field = if recovery { "recoveryCode" } else { "code" };
    let reply = target
        .post(
            "api/v1/auth/login/totp",
            serde_json::json!({
                "challenge": challenge, field: code.trim(),
                "client": "native", "device": { "name": device_name },
            }),
        )
        .await?;
    device_credential(&reply.body)
}

/// An OIDC sign-in waiting for the browser.
pub struct OidcSignIn {
    pub target: SignInTarget,
    /// The server URL to open in the system browser.
    pub start_url: Url,
    verifier: Zeroizing<String>,
    listener: TcpListener,
}

impl OidcSignIn {
    pub async fn start(target: SignInTarget, slug: &str) -> Result<Self, Error> {
        if !target.meta.oidc_providers.iter().any(|p| p.slug == slug) {
            return Err(Error::InvalidRequest);
        }
        let listener = TcpListener::bind(("127.0.0.1", 0))
            .await
            .map_err(|_| Error::InvalidRequest)?;
        let port = listener
            .local_addr()
            .map_err(|_| Error::InvalidRequest)?
            .port();
        let verifier = new_verifier()?;
        let mut start_url = target
            .base
            .join(&format!("api/v1/auth/oidc/{slug}/start"))
            .map_err(|_| Error::InvalidRequest)?;
        start_url
            .query_pairs_mut()
            .append_pair("client", "native")
            .append_pair("redirect", &format!("http://127.0.0.1:{port}/callback"))
            .append_pair("codeChallenge", &challenge(&verifier));
        Ok(Self {
            target,
            start_url,
            verifier,
            listener,
        })
    }

    /// Waits for the browser's redirect to the loopback listener and returns
    /// the exchange code.
    pub async fn wait(&self, wait: Duration) -> Result<Zeroizing<String>, Error> {
        let deadline = Instant::now() + wait;
        loop {
            let (mut stream, _) = tokio::time::timeout_at(deadline, self.listener.accept())
                .await
                .map_err(|_| Error::SignInTimedOut)?
                .map_err(|_| Error::Protocol)?;
            let Ok(Ok(request)) =
                tokio::time::timeout(Duration::from_secs(10), read_request(&mut stream)).await
            else {
                continue;
            };
            let outcome = callback_result(&request);
            let (status, page) = match &outcome {
                Some(Ok(_)) => ("200 OK", PAGE_DONE),
                Some(Err(_)) => ("200 OK", PAGE_FAILED),
                None => ("404 Not Found", "Not found"),
            };
            let response = format!(
                "HTTP/1.1 {status}\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: {}\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n{page}",
                page.len()
            );
            let _ = stream.write_all(response.as_bytes()).await;
            let _ = stream.shutdown().await;
            if let Some(result) = outcome {
                return result;
            }
        }
    }

    /// Exchanges the code for a device credential.
    pub async fn exchange(
        &self,
        code: &str,
        device_name: &str,
    ) -> Result<Zeroizing<String>, Error> {
        let reply = self
            .target
            .post(
                "api/v1/auth/native/exchange",
                serde_json::json!({
                    "code": code, "codeVerifier": self.verifier.as_str(),
                    "device": { "name": device_name },
                }),
            )
            .await?;
        device_credential(&reply.body)
    }
}

const PAGE_DONE: &str = "<!doctype html><title>Bonnyread</title><p>Signed in. You can close this tab and return to Bonnyread.</p>";
const PAGE_FAILED: &str = "<!doctype html><title>Bonnyread</title><p>The sign-in did not complete. Return to Bonnyread and try again.</p>";

fn new_verifier() -> Result<Zeroizing<String>, Error> {
    let mut random = Zeroizing::new([0u8; 32]);
    SystemRandom::new()
        .fill(random.as_mut())
        .map_err(|_| Error::Protocol)?;
    Ok(Zeroizing::new(B64URL.encode(random.as_ref())))
}

/// The S256 code challenge (RFC 7636).
pub fn challenge(verifier: &str) -> String {
    B64URL.encode(digest(&SHA256, verifier.as_bytes()))
}

async fn read_request(stream: &mut tokio::net::TcpStream) -> std::io::Result<String> {
    let mut buffer = Vec::new();
    let mut chunk = [0u8; 1024];
    while !buffer.windows(4).any(|w| w == b"\r\n\r\n") {
        let n = stream.read(&mut chunk).await?;
        if n == 0 || buffer.len() + n > MAX_REQUEST {
            break;
        }
        buffer.extend_from_slice(&chunk[..n]);
    }
    Ok(String::from_utf8_lossy(&buffer).into_owned())
}

/// Reads the request line of the browser's redirect. `None` for requests
/// that are not the callback (a favicon, say), so the listener keeps
/// waiting.
fn callback_result(request: &str) -> Option<Result<Zeroizing<String>, Error>> {
    let line = request.lines().next()?;
    let mut parts = line.split(' ');
    let (Some("GET"), Some(target)) = (parts.next(), parts.next()) else {
        return None;
    };
    let url = Url::parse(&format!("http://127.0.0.1{target}")).ok()?;
    if url.path() != "/callback" {
        return None;
    }
    let query = |key: &str| {
        url.query_pairs()
            .find(|(k, _)| k == key)
            .map(|(_, v)| Zeroizing::new(v.into_owned()))
    };
    if let Some(code) = query("code").filter(|c| !c.is_empty() && c.len() <= 512) {
        return Some(Ok(code));
    }
    let error = query("error").map(|e| e.to_string()).unwrap_or_default();
    Some(Err(Error::Refused {
        code: error,
        detail: "The identity provider sign-in did not complete.".into(),
    }))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn challenge_matches_rfc7636_example() {
        // RFC 7636 appendix B.
        assert_eq!(
            challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
            "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
        );
        let verifier = new_verifier().unwrap();
        assert_eq!(verifier.len(), 43);
    }

    #[test]
    fn callback_parsing() {
        let ok = callback_result("GET /callback?code=abc_-1 HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(ok.unwrap().unwrap().as_str(), "abc_-1");
        assert!(callback_result("GET /favicon.ico HTTP/1.1\r\n\r\n").is_none());
        assert!(callback_result("POST /callback?code=x HTTP/1.1\r\n\r\n").is_none());
        match callback_result("GET /callback?error=invalid_credentials HTTP/1.1\r\n\r\n") {
            Some(Err(Error::Refused { code, .. })) => assert_eq!(code, "invalid_credentials"),
            _ => panic!("error redirect"),
        }
    }

    #[tokio::test]
    async fn loopback_listener_returns_the_code() {
        let listener = TcpListener::bind(("127.0.0.1", 0)).await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let target = SignInTarget {
            base: Url::parse("http://127.0.0.1:1/").unwrap(),
            meta: serde_json::from_value(serde_json::json!({
                "serverId": Uuid::new_v4(), "name": "x", "version": "0", "apiVersion": "0.1.0",
                "minClientApiVersion": "0.1.0",
            }))
            .unwrap(),
            urls: vec![],
            fingerprint: None,
            local: false,
        };
        let signin = OidcSignIn {
            target,
            start_url: Url::parse("http://127.0.0.1:1/").unwrap(),
            verifier: new_verifier().unwrap(),
            listener,
        };
        let browser = tokio::spawn(async move {
            for path in ["/favicon.ico", "/callback?code=the-code"] {
                let mut stream = tokio::net::TcpStream::connect(("127.0.0.1", port))
                    .await
                    .unwrap();
                stream
                    .write_all(format!("GET {path} HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n").as_bytes())
                    .await
                    .unwrap();
                let mut response = String::new();
                stream.read_to_string(&mut response).await.unwrap();
                assert!(response.starts_with("HTTP/1.1 "));
            }
        });
        let code = signin.wait(Duration::from_secs(5)).await.unwrap();
        assert_eq!(code.as_str(), "the-code");
        browser.await.unwrap();
    }
}
