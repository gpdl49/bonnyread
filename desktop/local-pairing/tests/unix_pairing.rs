#![cfg(any(target_os = "linux", target_os = "macos"))]

use std::{collections::VecDeque, path::PathBuf, sync::Mutex, time::Duration};

use bonnyread_local_pairing::{BeginPairing, LocalPairing, PairingError, TotpEnrollment};
use http_body_util::{BodyExt, Full};
use hyper::{
    body::{Bytes, Incoming},
    server::conn::http1,
    service::service_fn,
    Request, Response, Version,
};
use hyper_util::rt::TokioIo;
use serde_json::{json, Value};
use tokio::{io::AsyncReadExt, net::UnixListener, task::JoinHandle, time::timeout};

const SERVER_ID: &str = "d33d3799-4135-4df7-b3b3-caa6ddb97107";
const OTHER_ID: &str = "4c0263a8-677e-4847-b4cf-f1c8d0090485";
const DEVICE: &str = "Synthetic desktop";
const PAIRING_ID: &str = "synthetic-pair-id";
const DEVICE_TOKEN: &str = "brd_synthetic_device";

struct Exchange {
    method: &'static str,
    path: &'static str,
    input: Option<Value>,
    response: Response<Full<Bytes>>,
}

impl Exchange {
    fn meta(server_id: &str) -> Self {
        Self {
            method: "GET",
            path: "/api/v1/meta",
            input: None,
            response: response(
                200,
                json!({
                    "serverId": server_id, "name": "Bonnyread", "version": "0.1.0",
                    "apiVersion": "0.1.0", "minClientApiVersion": "0.1.0", "setupComplete": false,
                    "local": {"httpUrls": ["http://127.0.0.1:1"]}
                }),
            ),
        }
    }

    fn pair(result: Response<Full<Bytes>>) -> Self {
        Self {
            method: "POST",
            path: "/api/v1/local/pair",
            input: Some(json!({"device": {"name": DEVICE}})),
            response: result,
        }
    }
}

fn response(status: u16, body: Value) -> Response<Full<Bytes>> {
    Response::builder()
        .status(status)
        .header("Content-Type", "application/json")
        .body(Full::new(Bytes::from(body.to_string())))
        .unwrap()
}

fn listener() -> (tempfile::TempDir, UnixListener, PathBuf) {
    // Keep the address short even with macOS's long default TMPDIR.
    let directory = tempfile::Builder::new()
        .prefix("br-")
        .tempdir_in("/tmp")
        .unwrap();
    let path = directory.path().join("br.sock");
    let listener = UnixListener::bind(&path).unwrap();
    (directory, listener, path)
}

fn run_fixture(listener: UnixListener, connections: Vec<Vec<Exchange>>) -> JoinHandle<()> {
    tokio::spawn(async move {
        for exchanges in connections {
            let (socket, _) = listener.accept().await.unwrap();
            let exchanges = Mutex::new(VecDeque::from(exchanges));
            let service = service_fn(|request: Request<Incoming>| async {
                let expected = exchanges
                    .lock()
                    .unwrap()
                    .pop_front()
                    .expect("unexpected request");
                assert_eq!(request.method(), expected.method);
                assert_eq!(request.uri().to_string(), expected.path);
                assert_eq!(request.version(), Version::HTTP_11);
                assert_eq!(request.headers()["host"], "localhost");
                for name in [
                    "authorization",
                    "cookie",
                    "origin",
                    "sec-fetch-site",
                    "forwarded",
                ] {
                    assert!(!request.headers().contains_key(name));
                }
                if expected.input.is_some() {
                    assert_eq!(request.headers()["content-type"], "application/json");
                }
                let body = request.into_body().collect().await.unwrap().to_bytes();
                match expected.input {
                    Some(input) => {
                        assert_eq!(serde_json::from_slice::<Value>(&body).unwrap(), input)
                    }
                    None => assert!(body.is_empty()),
                }
                Ok::<_, std::convert::Infallible>(expected.response)
            });
            http1::Builder::new()
                .serve_connection(TokioIo::new(socket), service)
                .await
                .unwrap();
            assert!(exchanges.lock().unwrap().is_empty(), "missing request");
        }
    })
}

async fn finish_fixture(fixture: JoinHandle<()>) {
    timeout(Duration::from_secs(2), fixture)
        .await
        .unwrap()
        .unwrap();
}

fn owner_requested() -> Exchange {
    Exchange::pair(response(
        200,
        json!({"step": "create-owner", "pairingId": PAIRING_ID}),
    ))
}

#[tokio::test]
async fn first_owner_uses_verified_connections_and_the_same_device() {
    for enroll_totp in [false, true] {
        let (_directory, listener, path) = listener();
        let totp = json!({"secret": "AEBAGBAFAYDQQCIKBMGA2DQPCAIREEYU", "code": "012345"});
        let mut payload = json!({
            "pairingId": PAIRING_ID, "username": "owner", "password": "synthetic-passphrase",
            "device": {"name": DEVICE}
        });
        let mut result = json!({"deviceCredential": DEVICE_TOKEN});
        if enroll_totp {
            payload["totp"] = totp.clone();
            result["recoveryCodes"] = json!(["synthetic-recovery-code"]);
        }
        let server = run_fixture(
            listener,
            vec![
                vec![Exchange::meta(SERVER_ID), owner_requested()],
                vec![
                    Exchange::meta(SERVER_ID),
                    Exchange {
                        method: "POST",
                        path: "/api/v1/local/pair/complete",
                        input: Some(payload),
                        response: response(200, result),
                    },
                ],
            ],
        );
        let client = LocalPairing::new(path, current_uid(), None).unwrap();
        let BeginPairing::CreateOwner(pending) = client.begin(DEVICE).await.unwrap() else {
            panic!("expected Owner form");
        };
        assert_eq!(pending.server().server_id.to_string(), SERVER_ID);
        let mut paired = pending
            .complete(
                "owner",
                "synthetic-passphrase",
                enroll_totp.then(|| TotpEnrollment {
                    secret: totp["secret"].as_str().unwrap(),
                    code: totp["code"].as_str().unwrap(),
                }),
            )
            .await
            .unwrap();
        assert_eq!(paired.server().server_id.to_string(), SERVER_ID);
        assert!(paired.server().setup_complete);
        let codes = paired.take_recovery_codes();
        assert_eq!(codes.len(), usize::from(enroll_totp));
        if enroll_totp {
            assert_eq!(codes[0].as_str(), "synthetic-recovery-code");
        }
        assert!(paired.take_recovery_codes().is_empty());
        finish_fixture(server).await;
    }
}

#[tokio::test]
async fn wrong_kernel_uid_receives_no_http_bytes() {
    let (_directory, listener, path) = listener();
    let client = LocalPairing::new(path, current_uid() ^ 1, None).unwrap();
    let fixture = tokio::spawn(async move {
        let (mut socket, _) = listener.accept().await.unwrap();
        assert_eq!(socket.read(&mut [0]).await.unwrap(), 0);
    });
    assert_eq!(
        client.begin(DEVICE).await.err(),
        Some(PairingError::UnverifiedPeer)
    );
    finish_fixture(fixture).await;
}

#[tokio::test]
async fn saved_server_identity_mismatch_stops_before_pair() {
    let (_directory, listener, path) = listener();
    let server = run_fixture(listener, vec![vec![Exchange::meta(OTHER_ID)]]);
    let client = LocalPairing::new(path, current_uid(), Some(SERVER_ID.parse().unwrap())).unwrap();
    assert_eq!(
        client.begin(DEVICE).await.err(),
        Some(PairingError::ServerMismatch)
    );
    finish_fixture(server).await;
}

#[tokio::test]
async fn replacement_server_never_receives_owner_credentials() {
    let (directory, listener, path) = listener();
    let server = run_fixture(
        listener,
        vec![vec![Exchange::meta(SERVER_ID), owner_requested()]],
    );
    let client = LocalPairing::new(path.clone(), current_uid(), None).unwrap();
    let BeginPairing::CreateOwner(pending) = client.begin(DEVICE).await.unwrap() else {
        panic!("expected Owner form");
    };
    finish_fixture(server).await;
    std::fs::remove_file(&path).unwrap();
    let replacement = run_fixture(
        UnixListener::bind(&path).unwrap(),
        vec![vec![Exchange::meta(OTHER_ID)]],
    );
    let result = pending
        .complete("owner", "synthetic-passphrase", None)
        .await;
    assert_eq!(result.err(), Some(PairingError::ServerMismatch));
    finish_fixture(replacement).await;
    drop(directory);
}

#[tokio::test]
async fn existing_owner_outcomes_are_explicit() {
    let (_directory, listener, path) = listener();
    let server = run_fixture(
        listener,
        vec![
            vec![
                Exchange::meta(SERVER_ID),
                Exchange::pair(response(200, json!({"step": "sign-in"}))),
            ],
            vec![
                Exchange::meta(SERVER_ID),
                Exchange::pair(response(200, json!({"deviceCredential": DEVICE_TOKEN}))),
            ],
        ],
    );
    let client = LocalPairing::new(path, current_uid(), None).unwrap();
    assert!(matches!(
        client.begin(DEVICE).await.unwrap(),
        BeginPairing::SignIn(_)
    ));
    assert!(matches!(
        client.begin(DEVICE).await.unwrap(),
        BeginPairing::Paired(_)
    ));
    finish_fixture(server).await;
}

#[tokio::test]
async fn local_denial_is_reported_without_echoing_the_problem() {
    let (_directory, listener, path) = listener();
    let deny = Exchange {
        response: response(
            403,
            json!({"code": "local_peer_not_allowed", "detail": DEVICE_TOKEN}),
        ),
        ..Exchange::meta(SERVER_ID)
    };
    let server = run_fixture(listener, vec![vec![deny]]);
    let client = LocalPairing::new(path, current_uid(), None).unwrap();
    let error = client.begin(DEVICE).await.err().unwrap();
    assert_eq!(error, PairingError::PeerNotAllowed);
    assert!(!format!("{error:?} {error}").contains(DEVICE_TOKEN));
    finish_fixture(server).await;
}

#[tokio::test]
async fn rejects_redirects_and_invalid_pairing_responses() {
    let (_directory, listener, path) = listener();
    let redirect = Response::builder()
        .status(307)
        .header("Location", "http://127.0.0.1:1/api/v1/local/pair")
        .body(Full::new(Bytes::new()))
        .unwrap();
    let server = run_fixture(
        listener,
        vec![
            vec![Exchange::meta(SERVER_ID), Exchange::pair(redirect)],
            vec![
                Exchange::meta(SERVER_ID),
                Exchange::pair(response(
                    200,
                    json!({
                        "step": "create-owner", "deviceCredential": DEVICE_TOKEN
                    }),
                )),
            ],
            vec![
                Exchange::meta(SERVER_ID),
                Exchange::pair(response(
                    200,
                    json!({
                        "step": "sign-in", "padding": "x".repeat(70_000)
                    }),
                )),
            ],
        ],
    );
    let client = LocalPairing::new(path, current_uid(), None).unwrap();
    for _ in 0..3 {
        assert_eq!(
            client.begin(DEVICE).await.err(),
            Some(PairingError::Protocol)
        );
    }
    finish_fixture(server).await;
}

// Read the same kernel credential used by the transport, without a dependency
// on the shell environment or the account name configured on the test host.
fn current_uid() -> u32 {
    tokio::net::UnixStream::pair()
        .unwrap()
        .0
        .peer_cred()
        .unwrap()
        .uid()
}

#[tokio::test]
async fn unresponsive_peer_times_out_and_disconnects() {
    let (_directory, listener, path) = listener();
    let client = LocalPairing::new(path, current_uid(), None).unwrap();
    let pairing = tokio::spawn(async move { client.begin(DEVICE).await });
    let (mut socket, _) = listener.accept().await.unwrap();
    let mut request = Vec::new();
    while !request.ends_with(b"\r\n\r\n") {
        request.push(socket.read_u8().await.unwrap());
    }
    assert!(request.starts_with(b"GET /api/v1/meta HTTP/1.1\r\n"));
    tokio::time::pause();
    tokio::time::advance(Duration::from_secs(11)).await;
    assert_eq!(pairing.await.unwrap().err(), Some(PairingError::Timeout));
    assert_eq!(socket.read(&mut [0]).await.unwrap(), 0);
}
