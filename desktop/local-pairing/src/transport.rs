use std::{path::Path, time::Duration};

use http_body_util::{BodyExt, Full, Limited};
use hyper::{
    body::Bytes,
    client::conn::http1::{self, SendRequest},
    header, Method, Request, StatusCode, Version,
};
use hyper_util::rt::TokioIo;
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use tokio::{net::UnixStream, task::AbortHandle, time::timeout};

use crate::PairingError;

const CONNECT_TIMEOUT: Duration = Duration::from_secs(2);
const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_REQUEST: usize = 8192; // The server's local JSON limit.
const MAX_RESPONSE: usize = 64 * 1024;

pub(super) struct Connection {
    sender: SendRequest<Full<Bytes>>,
    driver: AbortHandle,
}

impl Connection {
    pub(super) async fn connect(path: &Path, service_uid: u32) -> Result<Self, PairingError> {
        let stream = timeout(CONNECT_TIMEOUT, UnixStream::connect(path))
            .await
            .map_err(|_| PairingError::Timeout)?
            .map_err(|_| PairingError::Unavailable)?;
        let peer = stream
            .peer_cred()
            .map_err(|_| PairingError::UnverifiedPeer)?;
        if peer.uid() != service_uid {
            return Err(PairingError::UnverifiedPeer);
        }
        let (sender, connection) = http1::handshake(TokioIo::new(stream))
            .await
            .map_err(|_| PairingError::Protocol)?;
        let driver = tokio::spawn(async move {
            let _ = connection.await;
        })
        .abort_handle();
        Ok(Self { sender, driver })
    }

    pub(super) async fn get<T: DeserializeOwned>(
        &mut self,
        path: &'static str,
    ) -> Result<T, PairingError> {
        self.request(Method::GET, path, Bytes::new()).await
    }

    pub(super) async fn post<T: DeserializeOwned>(
        &mut self,
        path: &'static str,
        payload: &impl Serialize,
    ) -> Result<T, PairingError> {
        let body = serde_json::to_vec(payload).map_err(|_| PairingError::InvalidInput)?;
        if body.len() > MAX_REQUEST {
            return Err(PairingError::InvalidInput);
        }
        self.request(Method::POST, path, Bytes::from(body)).await
    }

    async fn request<T: DeserializeOwned>(
        &mut self,
        method: Method,
        path: &'static str,
        body: Bytes,
    ) -> Result<T, PairingError> {
        let mut builder = Request::builder()
            .uri(path)
            .version(Version::HTTP_11)
            .header(header::HOST, "localhost");
        if method == Method::POST {
            builder = builder.header(header::CONTENT_TYPE, "application/json");
        }
        let request = builder
            .method(method)
            .body(Full::new(body))
            .map_err(|_| PairingError::Protocol)?;

        timeout(REQUEST_TIMEOUT, async {
            let response = self
                .sender
                .send_request(request)
                .await
                .map_err(|_| PairingError::Protocol)?;
            let status = response.status();
            if response.version() != Version::HTTP_11 || status.is_redirection() {
                return Err(PairingError::Protocol);
            }
            if status != StatusCode::OK && status != StatusCode::FORBIDDEN {
                return Err(PairingError::Rejected(status.as_u16()));
            }
            let body = Limited::new(response.into_body(), MAX_RESPONSE)
                .collect()
                .await
                .map_err(|_| PairingError::Protocol)?
                .to_bytes();
            if status == StatusCode::FORBIDDEN {
                #[derive(Deserialize)]
                struct Problem<'a> {
                    code: &'a str,
                }
                return match serde_json::from_slice::<Problem<'_>>(&body) {
                    Ok(problem) if problem.code == "local_peer_not_allowed" => {
                        Err(PairingError::PeerNotAllowed)
                    }
                    _ => Err(PairingError::Rejected(status.as_u16())),
                };
            }
            serde_json::from_slice(&body).map_err(|_| PairingError::Protocol)
        })
        .await
        .map_err(|_| PairingError::Timeout)?
    }
}

impl Drop for Connection {
    fn drop(&mut self) {
        self.driver.abort();
    }
}
