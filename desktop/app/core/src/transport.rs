//! The native transport (API-080, API-082, API-084, API-090). The device
//! credential stays in Rust: callers pass a path and get a response.

use std::{sync::Arc, time::Duration};

use reqwest::{redirect::Policy, Method};
use rustls::{
    client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier},
    crypto::{
        ring as ring_provider, verify_tls12_signature, verify_tls13_signature, CryptoProvider,
    },
    pki_types::{CertificateDer, ServerName, UnixTime},
    CertificateError, DigitallySignedStruct, SignatureScheme,
};
use serde::{Deserialize, Serialize};
use tokio::time::timeout;
use url::Url;
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::{credentials::CredentialStore, profiles::ServerProfile, Error};

/// The API version this app's bundled UI was built against (API-084).
pub const APP_API_VERSION: &str = "0.1.0";

pub(crate) const URL_TIMEOUT: Duration = Duration::from_secs(2);
pub(crate) const REQUEST_TIMEOUT: Duration = Duration::from_secs(60);
const MAX_META: usize = 64 * 1024;
const MAX_RESPONSE: usize = 64 * 1024 * 1024;

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Meta {
    pub server_id: Uuid,
    pub name: String,
    pub version: String,
    pub api_version: String,
    pub min_client_api_version: String,
    #[serde(default)]
    pub setup_complete: bool,
    #[serde(default)]
    pub sign_in_methods: Vec<String>,
    #[serde(default)]
    pub oidc_providers: Vec<OidcProvider>,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct OidcProvider {
    pub slug: String,
    pub display_name: String,
}

#[derive(Debug, Serialize)]
pub struct ApiResponse {
    pub status: u16,
    pub headers: Vec<(String, String)>,
    pub body: Vec<u8>,
}

/// An authenticated connection to one profile's server.
pub struct NativeClient {
    server_id: Uuid,
    base: Url,
    http: reqwest::Client,
    credential: Zeroizing<String>,
    meta: Meta,
}

impl NativeClient {
    /// Tries the profile's URLs in order with a 2-second timeout each and
    /// verifies `/meta.serverId` before reading the credential (API-090).
    pub async fn connect(
        profile: &ServerProfile,
        store: &dyn CredentialStore,
    ) -> Result<Self, Error> {
        let http = http_client(profile.cert_fingerprint.as_deref())?;
        let mut last = Error::Unreachable;
        for url in &profile.urls {
            let base = match base_url(url) {
                Ok(base) => base,
                Err(err) => {
                    last = err;
                    continue;
                }
            };
            match timeout(URL_TIMEOUT, fetch_meta(&http, &base)).await {
                Ok(Ok(meta)) => {
                    if meta.server_id != profile.server_id {
                        // Never try the next URL with a credential after a
                        // wrong server answered: warn the user instead.
                        return Err(Error::ServerMismatch);
                    }
                    check_version(&meta)?;
                    let credential = store.get(profile.server_id)?.ok_or(Error::NoCredential)?;
                    return Ok(Self {
                        server_id: profile.server_id,
                        base,
                        http,
                        credential,
                        meta,
                    });
                }
                Ok(Err(err @ Error::Pinning)) => return Err(err),
                Ok(Err(err)) => last = err,
                Err(_) => last = Error::Unreachable,
            }
        }
        Err(last)
    }

    pub fn server_id(&self) -> Uuid {
        self.server_id
    }

    pub fn base(&self) -> &Url {
        &self.base
    }

    pub fn meta(&self) -> &Meta {
        &self.meta
    }

    /// Sends one API request with the device bearer. Only `/api/v1/` paths
    /// are forwarded; caller-supplied credentials and cookies are dropped.
    pub async fn request(
        &self,
        method: &str,
        path: &str,
        headers: &[(String, String)],
        body: Vec<u8>,
    ) -> Result<ApiResponse, Error> {
        if !path.starts_with("/api/v1/") || path.contains("..") || path.contains('#') {
            return Err(Error::InvalidRequest);
        }
        let method = Method::from_bytes(method.as_bytes()).map_err(|_| Error::InvalidRequest)?;
        let url = self
            .base
            .join(path.trim_start_matches('/'))
            .map_err(|_| Error::InvalidRequest)?;
        if url.origin() != self.base.origin() {
            return Err(Error::InvalidRequest);
        }
        let mut request = self
            .http
            .request(method, url)
            .bearer_auth(self.credential.as_str())
            .timeout(REQUEST_TIMEOUT);
        for (name, value) in headers {
            let lower = name.to_ascii_lowercase();
            if matches!(
                lower.as_str(),
                "authorization" | "cookie" | "host" | "content-length" | "x-api-key" | "connection"
            ) {
                continue;
            }
            request = request.header(name, value);
        }
        if !body.is_empty() {
            request = request.body(body);
        }
        let mut response = request.send().await.map_err(|_| Error::Unreachable)?;
        let status = response.status().as_u16();
        let headers = response
            .headers()
            .iter()
            .filter(|(name, _)| *name != reqwest::header::SET_COOKIE)
            .filter_map(|(name, value)| Some((name.to_string(), value.to_str().ok()?.to_owned())))
            .collect();
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(|_| Error::Unreachable)? {
            if body.len() + chunk.len() > MAX_RESPONSE {
                return Err(Error::Protocol);
            }
            body.extend_from_slice(&chunk);
        }
        Ok(ApiResponse {
            status,
            headers,
            body,
        })
    }
}

impl NativeClient {
    /// Opens a long-lived response (the event stream) with the bearer and no
    /// overall timeout. Only the event stream path is allowed.
    pub(crate) async fn open_stream(
        &self,
        path: &str,
        headers: &[(String, String)],
    ) -> Result<reqwest::Response, Error> {
        if !path.starts_with("/api/v1/events") || path.contains("..") || path.contains('#') {
            return Err(Error::InvalidRequest);
        }
        let url = self
            .base
            .join(path.trim_start_matches('/'))
            .map_err(|_| Error::InvalidRequest)?;
        let mut request = self.http.get(url).bearer_auth(self.credential.as_str());
        for (name, value) in headers {
            request = request.header(name, value);
        }
        request.send().await.map_err(|_| Error::Unreachable)
    }
}

/// Reads `/api/v1/meta` without credentials, for adding a remote profile.
pub async fn probe(url: &str, cert_fingerprint: Option<&str>) -> Result<(Url, Meta), Error> {
    let http = http_client(cert_fingerprint)?;
    let base = base_url(url)?;
    let meta = timeout(URL_TIMEOUT, fetch_meta(&http, &base))
        .await
        .map_err(|_| Error::Unreachable)??;
    Ok((base, meta))
}

/// Claims a remote pairing code or secret (API-099) on a server whose
/// identity was verified with [`probe`].
pub async fn claim(
    base: &Url,
    expected: Uuid,
    cert_fingerprint: Option<&str>,
    code: &str,
    device_name: &str,
) -> Result<Zeroizing<String>, Error> {
    let http = http_client(cert_fingerprint)?;
    // Recheck the identity right before sending the secret.
    let meta = timeout(URL_TIMEOUT, fetch_meta(&http, base))
        .await
        .map_err(|_| Error::Unreachable)??;
    if meta.server_id != expected {
        return Err(Error::ServerMismatch);
    }
    let code = code.trim();
    let field = if code.len() > 16 { "secret" } else { "code" };
    let body = serde_json::json!({ field: code, "device": { "name": device_name } });
    let response = http
        .post(
            base.join("api/v1/pairing/claim")
                .map_err(|_| Error::InvalidRequest)?,
        )
        .header("content-type", "application/json")
        .body(serde_json::to_vec(&body).map_err(|_| Error::InvalidRequest)?)
        .timeout(REQUEST_TIMEOUT)
        .send()
        .await
        .map_err(|_| Error::Unreachable)?;
    let status = response.status().as_u16();
    if status != 200 {
        return Err(Error::Rejected(status));
    }
    #[derive(Deserialize)]
    #[serde(rename_all = "camelCase")]
    struct Claimed {
        device_credential: Zeroizing<String>,
    }
    let bytes = response.bytes().await.map_err(|_| Error::Protocol)?;
    let claimed: Claimed = serde_json::from_slice(&bytes).map_err(|_| Error::Protocol)?;
    if !claimed.device_credential.starts_with("brd_") {
        return Err(Error::Protocol);
    }
    Ok(claimed.device_credential)
}

/// The canonical form stored in profiles (a trailing slash on the path).
pub fn normalise_url(url: &str) -> Result<String, Error> {
    base_url(url).map(String::from)
}

pub(crate) fn base_url(url: &str) -> Result<Url, Error> {
    let mut base = Url::parse(url).map_err(|_| Error::InvalidUrl)?;
    if !matches!(base.scheme(), "http" | "https")
        || base.host().is_none()
        || !base.username().is_empty()
        || base.password().is_some()
    {
        return Err(Error::InvalidUrl);
    }
    base.set_query(None);
    base.set_fragment(None);
    if !base.path().ends_with('/') {
        let path = format!("{}/", base.path());
        base.set_path(&path);
    }
    Ok(base)
}

pub(crate) async fn fetch_meta(http: &reqwest::Client, base: &Url) -> Result<Meta, Error> {
    let url = base.join("api/v1/meta").map_err(|_| Error::InvalidUrl)?;
    let mut response = http.get(url).send().await.map_err(classify)?;
    if response.status() != reqwest::StatusCode::OK {
        return Err(Error::Rejected(response.status().as_u16()));
    }
    let mut body = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(|_| Error::Protocol)? {
        if body.len() + chunk.len() > MAX_META {
            return Err(Error::Protocol);
        }
        body.extend_from_slice(&chunk);
    }
    let meta: Meta = serde_json::from_slice(&body).map_err(|_| Error::Protocol)?;
    if meta.server_id.is_nil() {
        return Err(Error::Protocol);
    }
    Ok(meta)
}

fn classify(err: reqwest::Error) -> Error {
    // A pin mismatch is fatal, not a reason to try the next URL (API-082).
    let mut source: Option<&dyn std::error::Error> = Some(&err);
    while let Some(current) = source {
        if let Some(tls) = current.downcast_ref::<rustls::Error>() {
            if matches!(
                tls,
                rustls::Error::InvalidCertificate(CertificateError::ApplicationVerificationFailure)
            ) {
                return Error::Pinning;
            }
        }
        if current.to_string().contains("pinned key") {
            return Error::Pinning;
        }
        source = current.source();
    }
    Error::Unreachable
}

/// API-084: same major, server minor at least the app's, and the app at
/// least the server's minimum. Development builds that are not semantic
/// versions are accepted.
pub fn check_version(meta: &Meta) -> Result<(), Error> {
    let (Some(app), Some(server)) = (semver(APP_API_VERSION), semver(&meta.api_version)) else {
        return Ok(());
    };
    let compatible = app.0 == server.0
        && server.1 >= app.1
        && semver(&meta.min_client_api_version).is_none_or(|min| app >= min);
    if compatible {
        Ok(())
    } else {
        Err(Error::IncompatibleServer(meta.version.clone()))
    }
}

fn semver(value: &str) -> Option<(u64, u64, u64)> {
    let core = value.trim_start_matches('v').split(['-', '+']).next()?;
    let mut parts = core.split('.').map(|p| p.parse::<u64>().ok());
    Some((
        parts.next()??,
        parts.next()??,
        parts.next().flatten().unwrap_or(0),
    ))
}

pub(crate) fn http_client(cert_fingerprint: Option<&str>) -> Result<reqwest::Client, Error> {
    let builder = reqwest::Client::builder()
        .redirect(Policy::none())
        .connect_timeout(URL_TIMEOUT)
        .no_proxy()
        .user_agent(concat!("bonnyread-desktop/", env!("CARGO_PKG_VERSION")));
    let builder = match cert_fingerprint {
        None => builder.use_rustls_tls(),
        Some(pin) => builder.use_preconfigured_tls(pinned_tls(parse_pin(pin)?)),
    };
    builder.build().map_err(|_| Error::Protocol)
}

fn parse_pin(pin: &str) -> Result<[u8; 32], Error> {
    let hex: String = pin.chars().filter(|c| *c != ':').collect();
    if hex.len() != 64 {
        return Err(Error::Pinning);
    }
    let mut out = [0u8; 32];
    for (i, byte) in out.iter_mut().enumerate() {
        *byte = u8::from_str_radix(&hex[i * 2..i * 2 + 2], 16).map_err(|_| Error::Pinning)?;
    }
    Ok(out)
}

fn pinned_tls(pin: [u8; 32]) -> rustls::ClientConfig {
    // Ring keeps the build free of a C toolchain requirement beyond cc.
    #[allow(deprecated)]
    let provider = Arc::new(ring_provider::default_provider());
    let mut config = rustls::ClientConfig::builder_with_provider(provider.clone())
        .with_safe_default_protocol_versions()
        .expect("ring supports the default protocol versions")
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(SpkiPin { pin, provider }))
        .with_no_client_auth();
    config.alpn_protocols = vec![b"http/1.1".to_vec()];
    config
}

/// Hex SHA-256 of the certificate's DER SubjectPublicKeyInfo.
pub fn spki_sha256(cert: &[u8]) -> Result<[u8; 32], Error> {
    let der = CertificateDer::from(cert);
    let cert = webpki::EndEntityCert::try_from(&der).map_err(|_| Error::Pinning)?;
    let digest = ring::digest::digest(
        &ring::digest::SHA256,
        cert.subject_public_key_info().as_ref(),
    );
    digest.as_ref().try_into().map_err(|_| Error::Pinning)
}

/// Accepts only the pinned key; a mismatch is fatal (API-082). Handshake
/// signatures are still verified against that key.
#[derive(Debug)]
struct SpkiPin {
    pin: [u8; 32],
    provider: Arc<CryptoProvider>,
}

impl ServerCertVerifier for SpkiPin {
    fn verify_server_cert(
        &self,
        end_entity: &CertificateDer<'_>,
        _intermediates: &[CertificateDer<'_>],
        _server_name: &ServerName<'_>,
        _ocsp_response: &[u8],
        _now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        match spki_sha256(end_entity) {
            // The pin is public, so the comparison need not be constant time.
            Ok(digest) if digest == self.pin => Ok(ServerCertVerified::assertion()),
            _ => Err(rustls::Error::InvalidCertificate(
                CertificateError::ApplicationVerificationFailure,
            )),
        }
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls12_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls13_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.provider
            .signature_verification_algorithms
            .supported_schemes()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn meta(api: &str, min: &str) -> Meta {
        Meta {
            server_id: Uuid::new_v4(),
            name: "Bonnyread".into(),
            version: api.into(),
            api_version: api.into(),
            min_client_api_version: min.into(),
            setup_complete: true,
            sign_in_methods: vec![],
            oidc_providers: vec![],
        }
    }

    #[test]
    fn version_negotiation() {
        assert!(check_version(&meta("0.1.0", "0.1.0")).is_ok());
        assert!(check_version(&meta("0.4.2", "0.1.0")).is_ok());
        assert!(check_version(&meta("dev", "0.1.0")).is_ok());
        assert!(matches!(
            check_version(&meta("1.0.0", "0.1.0")),
            Err(Error::IncompatibleServer(_))
        ));
        assert!(matches!(
            check_version(&meta("0.2.0", "0.2.0")),
            Err(Error::IncompatibleServer(_))
        ));
        assert!(matches!(
            check_version(&meta("0.0.9", "0.0.1")),
            Err(Error::IncompatibleServer(_))
        ));
    }

    #[test]
    fn base_urls() {
        assert_eq!(
            base_url("http://127.0.0.1:7979").unwrap().as_str(),
            "http://127.0.0.1:7979/"
        );
        assert_eq!(
            base_url("https://media.example/br?x#y")
                .unwrap()
                .join("api/v1/meta")
                .unwrap()
                .as_str(),
            "https://media.example/br/api/v1/meta"
        );
        for bad in [
            "ftp://x",
            "https://u:p@x",
            "/relative",
            "file:///etc/passwd",
        ] {
            assert_eq!(base_url(bad).err(), Some(Error::InvalidUrl), "{bad}");
        }
    }

    #[test]
    fn pins() {
        let hex = "AB".repeat(32);
        assert_eq!(parse_pin(&hex).unwrap(), [0xab; 32]);
        let colons = vec!["ab"; 32].join(":");
        assert_eq!(parse_pin(&colons).unwrap(), [0xab; 32]);
        assert_eq!(parse_pin("abc"), Err(Error::Pinning));
    }

    #[test]
    fn spki_digest_matches_the_public_key_info() {
        let key = rcgen::KeyPair::generate().unwrap();
        let cert = rcgen::CertificateParams::new(vec!["localhost".into()])
            .unwrap()
            .self_signed(&key)
            .unwrap();
        let expected = ring::digest::digest(
            &ring::digest::SHA256,
            &rcgen::PublicKeyData::subject_public_key_info(&key),
        );
        assert_eq!(
            spki_sha256(cert.der()).unwrap().as_slice(),
            expected.as_ref()
        );
    }
}
