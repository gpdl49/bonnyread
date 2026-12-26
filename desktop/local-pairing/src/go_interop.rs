use std::{
    env, fs,
    net::SocketAddr,
    path::{Path, PathBuf},
    process::{Child, Command},
    time::Duration,
};

use http_body_util::{BodyExt, Empty, Limited};
use hyper::{
    body::Bytes,
    client::conn::http1,
    header::{self, HeaderValue},
    Request, StatusCode,
};
use hyper_util::rt::TokioIo;
use serde_json::Value;
use tokio::{
    net::TcpStream,
    time::{sleep, timeout},
};

use crate::{
    current_account, transport::Connection, BeginPairing, LocalPairing, PairingError, PendingOwner,
    Server, ServiceId,
};

const DEVICE: &str = "Synthetic desktop";
const USERNAME: &str = "fixture-owner";
const PASSWORD: &str = "Pairing-fixture-paper-lantern-235";

struct Fixture(Child);

impl Fixture {
    async fn start(dir: &Path, socket: &Path) -> (Self, SocketAddr) {
        fs::create_dir(dir).unwrap();
        let ready = dir.join("ready");
        let binary = PathBuf::from(env::var_os("BONNYREAD_PAIRING_FIXTURE").expect(
            "set BONNYREAD_PAIRING_FIXTURE to the absolute path of the Go testdata/pairing-server binary",
        ));
        assert!(binary.is_absolute(), "fixture binary path must be absolute");
        let mut command = Command::new(binary);
        command.env_clear();
        // Windows processes need these to load system libraries.
        #[cfg(windows)]
        for key in ["SystemRoot", "windir", "TEMP", "TMP"] {
            if let Some(value) = env::var_os(key) {
                command.env(key, value);
            }
        }
        let mut fixture = Self(
            command
                .current_dir(dir)
                .arg(dir)
                .arg(socket)
                .arg(&ready)
                .spawn()
                .expect("start the Go pairing fixture"),
        );
        let address: SocketAddr = timeout(Duration::from_secs(35), async {
            loop {
                if let Some(status) = fixture.0.try_wait().unwrap() {
                    panic!("Go pairing fixture exited during startup: {status}");
                }
                match fs::read_to_string(&ready) {
                    Ok(address) => break address.parse().expect("fixture TCP address"),
                    Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
                        sleep(Duration::from_millis(25)).await;
                    }
                    Err(err) => panic!("read fixture TCP address: {err}"),
                }
            }
        })
        .await
        .expect("Go pairing fixture startup deadline");
        assert!(address.is_ipv4() && address.ip().is_loopback());
        (fixture, address)
    }
}

impl Drop for Fixture {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

#[cfg(unix)]
fn temp_root() -> PathBuf {
    fs::canonicalize(env::temp_dir()).unwrap()
}

// canonicalize would return a verbatim \\?\ path, which SQLite rejects.
#[cfg(windows)]
fn temp_root() -> PathBuf {
    env::temp_dir()
}

#[cfg(unix)]
fn endpoint(dir: &Path) -> PathBuf {
    dir.join("run/br.sock")
}

#[cfg(windows)]
fn endpoint(dir: &Path) -> PathBuf {
    let unique = dir.file_name().unwrap().to_str().unwrap();
    PathBuf::from(format!(r"\\.\pipe\bonnyread-test-{unique}"))
}

#[cfg(unix)]
fn other_account(uid: &ServiceId) -> ServiceId {
    uid ^ 1
}

#[cfg(windows)]
fn other_account(_: &ServiceId) -> ServiceId {
    // LocalSystem never runs this test's fixture.
    "S-1-5-18".into()
}

async fn begin_owner(client: &LocalPairing) -> PendingOwner {
    let BeginPairing::CreateOwner(pending) = client.begin(DEVICE).await.unwrap() else {
        panic!("expected the first Owner form");
    };
    assert!(!pending.server().setup_complete);
    pending
}

async fn who_am_i(address: SocketAddr, token: Option<&str>) -> (StatusCode, Value) {
    timeout(Duration::from_secs(5), async {
        let stream = TcpStream::connect(address).await.unwrap();
        let (mut sender, connection) = http1::handshake(TokioIo::new(stream)).await.unwrap();
        let driver = tokio::spawn(connection);
        let mut request = Request::builder()
            .uri("/api/v1/auth/me")
            .header(header::HOST, address.to_string());
        if let Some(token) = token {
            let mut authorization =
                HeaderValue::from_str(&format!("Bearer {token}")).expect("bearer header");
            authorization.set_sensitive(true);
            request = request.header(header::AUTHORIZATION, authorization);
        }
        let response = sender
            .send_request(request.body(Empty::<Bytes>::new()).unwrap())
            .await
            .expect("request the authenticated principal");
        let status = response.status();
        let body = Limited::new(response.into_body(), 16 * 1024)
            .collect()
            .await
            .expect("read the principal response");
        driver.abort();
        let json = serde_json::from_slice(&body.to_bytes()).expect("principal response JSON");
        (status, json)
    })
    .await
    .expect("principal request deadline")
}

#[tokio::test]
#[ignore = "requires a built Go pairing fixture"]
#[allow(clippy::clone_on_copy)] // ServiceId is a String on Windows.
async fn first_run_against_go_server() {
    // Resolve /tmp and TMPDIR symlinks before Go checks socket ancestors.
    let tmp = tempfile::Builder::new()
        .prefix("br-pair-")
        .tempdir_in(temp_root())
        .unwrap();
    let socket = endpoint(tmp.path());
    // The fixture runs as this account, so it plays the service account.
    let uid = current_account().unwrap();
    let unpaired = LocalPairing::new(socket.clone(), uid.clone(), None).unwrap();

    let (original, _) = Fixture::start(&tmp.path().join("original"), &socket).await;
    let wrong_uid = LocalPairing::new(socket.clone(), other_account(&uid), None).unwrap();
    assert_eq!(
        wrong_uid.begin(DEVICE).await.err(),
        Some(PairingError::UnverifiedPeer)
    );
    let stale = begin_owner(&unpaired).await;
    let original_id = stale.server().server_id;
    drop(original);
    // A Windows pipe disappears with its last server handle.
    #[cfg(unix)]
    fs::remove_file(&socket).unwrap();

    let (_replacement, api) = Fixture::start(&tmp.path().join("replacement"), &socket).await;
    let pinned = LocalPairing::new(socket.clone(), uid.clone(), Some(original_id)).unwrap();
    assert_eq!(
        pinned.begin(DEVICE).await.err(),
        Some(PairingError::ServerMismatch)
    );
    assert_eq!(
        stale.complete(USERNAME, PASSWORD, None).await.err(),
        Some(PairingError::ServerMismatch)
    );

    let pending = begin_owner(&unpaired).await;
    let server_id = pending.server().server_id;
    assert_ne!(server_id, original_id);
    assert_eq!(pending.server().local.http_urls, [format!("http://{api}")]);
    let mut device = pending.complete(USERNAME, PASSWORD, None).await.unwrap();
    assert_eq!(device.server().server_id, server_id);
    assert!(device.server().setup_complete);
    assert!(device.take_recovery_codes().is_empty());

    // Read setup state from Go, independently of the PairedDevice flag.
    let mut ipc = Connection::connect(&socket, &uid).await.unwrap();
    let meta: Server = ipc.get("/api/v1/meta").await.unwrap();
    assert!(meta.setup_complete);
    assert_eq!(meta.server_id, server_id);

    assert_eq!(who_am_i(api, None).await.0, StatusCode::UNAUTHORIZED);
    // This test lives inside the crate so the bearer never needs a public
    // accessor or a write to the system credential store.
    let token = device
        .credential
        .as_ref()
        .expect("issued device credential");
    let (status, principal) = who_am_i(api, Some(token.as_str())).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(principal["credentialKind"], "device");
    assert_eq!(principal["user"]["username"], USERNAME);
    assert_eq!(principal["user"]["kind"], "human");
    assert_eq!(principal["user"]["role"], "owner");
    assert_eq!(principal["permissions"], serde_json::json!(["*"]));
    assert_eq!(principal["loopbackOnly"], true);
}
