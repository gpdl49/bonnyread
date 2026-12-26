//! The Bonnyread desktop shell (11-api-and-clients.md API-080..API-085).
//!
//! The window first shows the bundled first-run and server screens
//! (`desktop/index.html`). Once a profile is connected it loads the bundled
//! SvelteKit build. Every API call from either page goes through
//! `api_request`, which adds the device bearer in Rust; the webview never
//! sees the credential (API-080). No remote UI code is loaded (API-084).

#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod shell;
mod signin;

use std::{
    collections::HashMap,
    sync::{
        atomic::{AtomicU32, Ordering},
        Arc,
    },
};

use base64::{engine::general_purpose::STANDARD as B64, Engine};
use bonnyread_desktop_core::{
    add_remote_profile,
    events::{self, StreamMessage},
    remove_profile, CredentialStore, Elevation, Error, FirstRun, Keychain, LocalTarget,
    NativeClient, ProfileStore, ServerProfile, ServerSummary, ServiceControl, ServiceInstall,
    ServiceState, SnapshotStore, Step,
};
use bonnyread_local_pairing::PendingOwner;
use serde::Serialize;
use tauri::{
    async_runtime::JoinHandle, ipc::Channel, Manager, State, Url, WebviewUrl, WebviewWindowBuilder,
};
use tauri_plugin_opener::OpenerExt;
use tokio::sync::Mutex;
use uuid::Uuid;

const NATIVE_FETCH: &str = include_str!("../../ui/native-fetch.js");

pub(crate) struct App {
    profiles: Arc<ProfileStore>,
    credentials: Arc<dyn CredentialStore>,
    /// Offline snapshots of the web UI's views, one per server (API-103).
    snapshots: SnapshotStore,
    first_run: Option<FirstRun>,
    pending: Mutex<Option<PendingOwner>>,
    client: Mutex<Option<Arc<NativeClient>>>,
    device_name: String,
    /// Event streams opened by the webview, by ID.
    streams: std::sync::Mutex<HashMap<u32, JoinHandle<()>>>,
    next_stream: AtomicU32,
    /// The background stream that drives OS notifications.
    notifier: std::sync::Mutex<Option<JoinHandle<()>>>,
    /// A `bonnyread://pair` link waiting for the user's confirmation. The
    /// secret stays in Rust.
    pending_link: std::sync::Mutex<Option<shell::PairLink>>,
    /// A native sign-in in progress (API-102).
    signin: Mutex<Option<signin::Session>>,
    /// The LAN access state the firewall was last reconciled for (DEP-003).
    firewall_attempt: std::sync::Mutex<Option<bool>>,
}

impl App {
    pub(crate) async fn client(&self) -> Option<Arc<NativeClient>> {
        self.client.lock().await.clone()
    }

    /// The connected client or, after the app opened the web UI offline
    /// (API-103), a new connection to the active profile once its server
    /// answers again. Concurrent callers wait on the same attempt.
    async fn reconnect(&self, handle: &tauri::AppHandle) -> Result<Arc<NativeClient>> {
        let mut slot = self.client.lock().await;
        if let Some(client) = slot.as_ref() {
            return Ok(client.clone());
        }
        let profile = self
            .profiles
            .active()?
            .ok_or_else(|| fail("not-connected", "Connect to a server first."))?;
        let client = Arc::new(NativeClient::connect(&profile, self.credentials.as_ref()).await?);
        self.profiles.touch(profile.server_id)?;
        *slot = Some(client.clone());
        shell::start_notifier(handle, self, client.clone());
        Ok(client)
    }
}

/// Errors cross the IPC boundary as `{code, message}`.
#[derive(Serialize)]
pub(crate) struct CommandError {
    code: &'static str,
    message: String,
}

impl From<Error> for CommandError {
    fn from(err: Error) -> Self {
        let code = match &err {
            Error::IncompatibleServer(_) => "incompatible-server",
            Error::ServerMismatch => "server-mismatch",
            Error::Pinning => "pinning",
            Error::NoCredential => "no-credential",
            Error::Unreachable => "unreachable",
            Error::Pairing(bonnyread_local_pairing::PairingError::PeerNotAllowed) => {
                "peer-not-allowed"
            }
            Error::Pairing(bonnyread_local_pairing::PairingError::UnverifiedPeer) => {
                "unverified-peer"
            }
            Error::Pairing(bonnyread_local_pairing::PairingError::Unavailable) => {
                "service-unavailable"
            }
            Error::Service(_) => "service",
            Error::Refused { .. } => "refused",
            Error::SignInTimedOut => "signin-timeout",
            _ => "error",
        };
        Self {
            code,
            message: err.to_string(),
        }
    }
}

fn fail(code: &'static str, message: &str) -> CommandError {
    CommandError {
        code,
        message: message.into(),
    }
}

type Result<T> = std::result::Result<T, CommandError>;

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct DesktopState {
    /// `None` when no core is bundled beside the app (remote-only install).
    service: Option<ServiceState>,
    profiles: Vec<ServerProfile>,
    active: Option<Uuid>,
    connected: Option<Uuid>,
}

#[tauri::command]
async fn desktop_state(app: State<'_, App>) -> Result<DesktopState> {
    let service = match &app.first_run {
        Some(first_run) => first_run.service.status().await.ok(),
        None => None,
    };
    Ok(DesktopState {
        service,
        profiles: app.profiles.list()?,
        active: app.profiles.active()?.map(|p| p.server_id),
        connected: app.client().await.map(|c| c.server_id()),
    })
}

/// Installs (with an OS elevation prompt) and starts the local service,
/// then waits for its endpoint (API-104).
#[tauri::command]
async fn ensure_service(app: State<'_, App>, install: bool) -> Result<ServiceState> {
    let first_run = app
        .first_run
        .as_ref()
        .ok_or_else(|| fail("no-core", "No local core is installed with this app."))?;
    let state = first_run.ensure_service(install).await?;
    if state == ServiceState::Running {
        first_run.wait_for_endpoint().await?;
    }
    Ok(state)
}

#[derive(Serialize)]
#[serde(tag = "step", rename_all = "kebab-case")]
enum PairingStep {
    CreateOwner { server: ServerSummary },
    SignIn { server: ServerSummary },
    Paired { profile: ServerProfile },
}

#[tauri::command]
async fn begin_local_pairing(app: State<'_, App>) -> Result<PairingStep> {
    let first_run = app
        .first_run
        .as_ref()
        .ok_or_else(|| fail("no-core", "No local core is installed with this app."))?;
    match first_run.begin().await? {
        Step::CreateOwner(pending) => {
            let server = ServerSummary::from(pending.server());
            *app.pending.lock().await = Some(pending);
            Ok(PairingStep::CreateOwner { server })
        }
        Step::SignIn(server) => Ok(PairingStep::SignIn { server }),
        Step::Paired(profile) => Ok(PairingStep::Paired { profile }),
    }
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct OwnerCreated {
    profile: ServerProfile,
    recovery_codes: Vec<String>,
}

#[tauri::command]
async fn complete_owner(
    app: State<'_, App>,
    username: String,
    password: String,
) -> Result<OwnerCreated> {
    let first_run = app
        .first_run
        .as_ref()
        .ok_or_else(|| fail("no-core", "No local core is installed with this app."))?;
    // A failed completion needs a fresh begin, so the pending form is consumed.
    let pending = app
        .pending
        .lock()
        .await
        .take()
        .ok_or_else(|| fail("no-pending", "Start pairing again."))?;
    let (profile, codes) = first_run
        .complete_owner(pending, &username, &password)
        .await?;
    Ok(OwnerCreated {
        profile,
        recovery_codes: codes.iter().map(|c| c.to_string()).collect(),
    })
}

#[tauri::command]
async fn add_remote(
    app: State<'_, App>,
    url: String,
    code: String,
    fingerprint: Option<String>,
) -> Result<ServerProfile> {
    let fingerprint = fingerprint.filter(|f| !f.trim().is_empty());
    Ok(add_remote_profile(
        &app.profiles,
        app.credentials.as_ref(),
        &[url],
        None,
        fingerprint.as_deref(),
        &code,
        &app.device_name,
    )
    .await?)
}

/// The pending `bonnyread://pair` link, without its secret.
#[tauri::command]
fn pending_link(app: State<'_, App>) -> Option<shell::PairLinkView> {
    app.pending_link
        .lock()
        .unwrap()
        .as_ref()
        .map(shell::PairLink::view)
}

/// Pairs with the server of the pending link after the user confirmed it.
#[tauri::command]
async fn confirm_pending_link(app: State<'_, App>, accept: bool) -> Result<Option<ServerProfile>> {
    let link = app.pending_link.lock().unwrap().take();
    let Some(link) = link.filter(|_| accept) else {
        return Ok(None);
    };
    let profile = add_remote_profile(
        &app.profiles,
        app.credentials.as_ref(),
        &link.urls,
        Some(link.server_id),
        link.fingerprint.as_deref(),
        &link.secret,
        &app.device_name,
    )
    .await?;
    Ok(Some(profile))
}

#[tauri::command]
async fn forget_profile(app: State<'_, App>, server_id: Uuid) -> Result<()> {
    let mut client = app.client.lock().await;
    if client.as_ref().map(|c| c.server_id()) == Some(server_id) {
        *client = None;
        shell::stop_notifier(&app);
    }
    remove_profile(&app.profiles, app.credentials.as_ref(), server_id)?;
    app.snapshots.remove(server_id);
    Ok(())
}

/// Connects to a profile (API-090, API-084) and makes it active.
#[tauri::command]
async fn connect(
    handle: tauri::AppHandle,
    app: State<'_, App>,
    server_id: Uuid,
) -> Result<bonnyread_desktop_core::Meta> {
    let profile = app.profiles.get(server_id)?.ok_or(Error::UnknownProfile)?;
    let connected = NativeClient::connect(&profile, app.credentials.as_ref()).await;
    if matches!(connected, Err(Error::Unreachable)) {
        // The web UI can still open read-only from the snapshot (API-103).
        app.profiles.set_active(server_id)?;
        let mut client = app.client.lock().await;
        if client.as_ref().is_some_and(|c| c.server_id() != server_id) {
            *client = None;
            shell::stop_notifier(&app);
        }
    }
    let client = Arc::new(connected?);
    let meta = client.meta().clone();
    app.profiles.set_active(server_id)?;
    app.profiles.touch(server_id)?;
    // Streams of the previous server end with the switch.
    for (_, stream) in app.streams.lock().unwrap().drain() {
        stream.abort();
    }
    *app.client.lock().await = Some(client.clone());
    shell::start_notifier(&handle, &app, client);
    Ok(meta)
}

/// Loads the bundled web UI in the main window. `offline` opens it for an
/// unreachable active server that has a snapshot, read-only (API-103).
#[tauri::command]
async fn open_web_ui(
    window: tauri::WebviewWindow,
    app: State<'_, App>,
    offline: Option<bool>,
) -> Result<()> {
    if app.client().await.is_none() {
        let snapshot = match (offline, app.profiles.active()?) {
            (Some(true), Some(profile)) => app.snapshots.load(profile.server_id)?,
            _ => None,
        };
        match (offline, snapshot) {
            (Some(true), None) => {
                return Err(fail(
                    "no-snapshot",
                    "This app has no saved view of the server yet.",
                ))
            }
            (_, None) => return Err(fail("not-connected", "Connect to a server first.")),
            (_, Some(_)) => {}
        }
    }
    let mut url = window.url().map_err(|e| fail("error", &e.to_string()))?;
    url.set_path("/");
    url.set_query(None);
    window
        .navigate(url)
        .map_err(|e| fail("error", &e.to_string()))
}

/// "Open in browser" (API-083) and the fallback for incompatible servers
/// (API-084): the server's own web UI in the system browser.
#[tauri::command]
async fn open_in_browser(
    handle: tauri::AppHandle,
    app: State<'_, App>,
    server_id: Uuid,
) -> Result<()> {
    let profile = app.profiles.get(server_id)?.ok_or(Error::UnknownProfile)?;
    let url = profile.urls.first().ok_or(Error::Unreachable)?;
    let parsed = Url::parse(url).map_err(|_| Error::InvalidUrl)?;
    if !matches!(parsed.scheme(), "http" | "https") {
        return Err(Error::InvalidUrl.into());
    }
    handle
        .opener()
        .open_url(parsed.as_str(), None::<&str>)
        .map_err(|e| fail("error", &e.to_string()))
}

#[derive(Serialize)]
struct ApiReply {
    status: u16,
    headers: Vec<(String, String)>,
    body: String,
}

/// The native transport for the web UI (API-074 native implementation,
/// API-080). Bodies travel base64-encoded.
#[tauri::command]
async fn api_request(
    handle: tauri::AppHandle,
    app: State<'_, App>,
    method: String,
    path: String,
    headers: Vec<(String, String)>,
    body: Option<String>,
) -> Result<ApiReply> {
    let body = match body {
        Some(body) => B64.decode(body).map_err(|_| Error::InvalidRequest)?,
        None => Vec::new(),
    };
    // Clone the client so concurrent requests do not wait on each other.
    let client = app.reconnect(&handle).await?;
    let response = client.request(&method, &path, &headers, body).await?;
    Ok(ApiReply {
        status: response.status,
        headers: response.headers,
        body: B64.encode(response.body),
    })
}

/// Opens the event stream for the webview's EventSource shim. The Rust side
/// reconnects with `Last-Event-ID`, so the server replays missed events or
/// sends `reset` (API-065).
#[tauri::command]
async fn events_open(
    handle: tauri::AppHandle,
    app: State<'_, App>,
    path: String,
    last_event_id: Option<String>,
    on_event: Channel<StreamMessage>,
) -> Result<u32> {
    if !path.starts_with("/api/v1/events") {
        return Err(Error::InvalidRequest.into());
    }
    let client = app.reconnect(&handle).await?;
    let id = app.next_stream.fetch_add(1, Ordering::Relaxed);
    let task = tauri::async_runtime::spawn(async move {
        let (tx, mut rx) = tokio::sync::mpsc::channel(256);
        let forward = async {
            while let Some(message) = rx.recv().await {
                if on_event.send(message).is_err() {
                    break;
                }
            }
        };
        let stream = events::run(&client, &path, last_event_id, tx);
        tokio::select! {
            _ = forward => {}
            _ = stream => {}
        }
    });
    app.streams.lock().unwrap().insert(id, task);
    Ok(id)
}

/// Saves the web UI's snapshot of the connected server's views (API-103).
#[tauri::command]
async fn snapshot_save(app: State<'_, App>, snapshot: String) -> Result<()> {
    let client = app
        .client()
        .await
        .ok_or_else(|| fail("not-connected", "Connect to a server first."))?;
    app.snapshots.save(client.server_id(), &snapshot)?;
    Ok(())
}

/// The active server's snapshot, for the read-only offline view.
#[tauri::command]
async fn snapshot_load(app: State<'_, App>) -> Result<Option<String>> {
    match app.profiles.active()? {
        Some(profile) => Ok(app.snapshots.load(profile.server_id)?),
        None => Ok(None),
    }
}

#[tauri::command]
fn events_close(app: State<'_, App>, id: u32) {
    if let Some(stream) = app.streams.lock().unwrap().remove(&id) {
        stream.abort();
    }
}

fn device_name() -> String {
    let host = std::env::var("COMPUTERNAME")
        .or_else(|_| std::env::var("HOSTNAME"))
        .ok()
        .or_else(|| {
            std::fs::read_to_string("/etc/hostname")
                .ok()
                .map(|h| h.trim().to_owned())
        })
        .filter(|h| !h.is_empty() && h.len() <= 40 && !h.chars().any(char::is_control));
    match host {
        Some(host) => format!("Bonnyread desktop on {host}"),
        None => "Bonnyread desktop".into(),
    }
}

/// Install options for the bundled core. Installers normally run
/// `bonnyread service install` themselves (DEP-030); the app's own install
/// path covers a missing or removed service.
fn service_install() -> ServiceInstall {
    let mut install = ServiceInstall::default();
    if !cfg!(target_os = "macos") {
        // Let the signed-in user pair (API-093); macOS uses the group.
        if let Some(user) = current_user() {
            install.grant_pairing.push(user);
        }
    }
    install
}

fn current_user() -> Option<String> {
    if cfg!(windows) {
        bonnyread_local_pairing::current_account()
            .ok()
            .map(|sid| sid.to_string())
    } else {
        std::env::var("USER").ok().filter(|u| !u.is_empty())
    }
}

fn main() {
    tauri::Builder::default()
        // First, so a second launch (or a deep link) reaches this instance.
        .plugin(tauri_plugin_single_instance::init(|handle, _argv, _cwd| {
            shell::show_main(handle)
        }))
        .plugin(tauri_plugin_deep_link::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_opener::init())
        .setup(|tauri_app| {
            let config_dir = tauri_app.path().app_config_dir()?;
            let profiles = Arc::new(ProfileStore::new(&config_dir));
            let snapshots = SnapshotStore::new(&config_dir);
            let credentials: Arc<dyn CredentialStore> = Arc::new(Keychain);
            let device_name = device_name();
            let first_run = ServiceControl::bundled_binary().and_then(|binary| {
                let install = service_install();
                let service =
                    ServiceControl::new(binary, Elevation::interactive(), install.scope.clone())
                        .ok()?;
                Some(FirstRun {
                    service,
                    local: LocalTarget::system_default(install.data_dir.as_deref()),
                    install,
                    profiles: profiles.clone(),
                    credentials: credentials.clone(),
                    device_name: device_name.clone(),
                })
            });
            tauri_app.manage(App {
                profiles,
                credentials,
                snapshots,
                first_run,
                pending: Mutex::new(None),
                client: Mutex::new(None),
                device_name,
                streams: Default::default(),
                next_stream: AtomicU32::new(1),
                notifier: Default::default(),
                pending_link: Default::default(),
                signin: Mutex::new(None),
                firewall_attempt: Default::default(),
            });
            WebviewWindowBuilder::new(
                tauri_app,
                "main",
                WebviewUrl::App("desktop/index.html".into()),
            )
            .title("Bonnyread")
            .inner_size(1200.0, 800.0)
            .initialization_script(NATIVE_FETCH)
            .on_navigation(|url| {
                // Only the bundled app may load in the main window.
                // tauri://localhost on macOS and Linux, http(s)://tauri.localhost
                // on Windows. Never a server's own UI (API-084).
                url.scheme() == "tauri"
                    || (matches!(url.scheme(), "http" | "https")
                        && url.host_str() == Some("tauri.localhost"))
            })
            .build()?;
            shell::setup(tauri_app)?;
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            desktop_state,
            ensure_service,
            begin_local_pairing,
            complete_owner,
            add_remote,
            forget_profile,
            connect,
            open_web_ui,
            open_in_browser,
            api_request,
            events_open,
            events_close,
            snapshot_save,
            snapshot_load,
            pending_link,
            confirm_pending_link,
            signin::signin_probe,
            signin::signin_password,
            signin::signin_totp,
            signin::signin_oidc,
            signin::signin_cancel,
            shell::stop_service,
            shell::discover_servers
        ])
        .run(tauri::generate_context!())
        .expect("run the Bonnyread desktop app");
}
