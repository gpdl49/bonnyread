//! Desktop shell integration (API-083): tray icon, OS notifications from the
//! event stream, and `bonnyread://` deep links.

use std::sync::Arc;

use bonnyread_desktop_core::{
    discovery,
    events::{self, StreamMessage},
    lan,
    links::{self, DeepLink},
    notify::Notifier,
    FirewallState, NativeClient,
};
use serde::Serialize;
use tauri::{
    menu::{Menu, MenuItem, PredefinedMenuItem},
    tray::TrayIconBuilder,
    AppHandle, Emitter, Manager, State, Url, WindowEvent,
};
use tauri_plugin_deep_link::DeepLinkExt;
use tauri_plugin_notification::NotificationExt;
use tauri_plugin_opener::OpenerExt;
use uuid::Uuid;

use crate::{App, CommandError};

/// A `bonnyread://pair` link (API-099) held until the user confirms it.
pub(crate) struct PairLink {
    pub server_id: Uuid,
    pub urls: Vec<String>,
    pub fingerprint: Option<String>,
    pub secret: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct PairLinkView {
    server_id: Uuid,
    urls: Vec<String>,
    fingerprint: Option<String>,
}

impl PairLink {
    pub(crate) fn view(&self) -> PairLinkView {
        PairLinkView {
            server_id: self.server_id,
            urls: self.urls.clone(),
            fingerprint: self.fingerprint.clone(),
        }
    }
}

pub(crate) fn show_main(handle: &AppHandle) {
    if let Some(window) = handle.get_webview_window("main") {
        let _ = window.unminimize();
        let _ = window.show();
        let _ = window.set_focus();
    }
}

/// Opens the first-run and server screens, for example to confirm a link.
fn show_desktop_page(handle: &AppHandle, query: &str) {
    show_main(handle);
    if let Some(window) = handle.get_webview_window("main") {
        if let Ok(mut url) = window.url() {
            url.set_path("/desktop/index.html");
            url.set_query(Some(query));
            let _ = window.navigate(url);
        }
    }
}

fn handle_link(handle: &AppHandle, link: &Url) {
    match links::parse(link.as_str()) {
        Ok(DeepLink::Pair {
            server_id,
            urls,
            fingerprint,
            secret,
        }) => {
            let app = handle.state::<App>();
            *app.pending_link.lock().unwrap() = Some(PairLink {
                server_id,
                urls,
                fingerprint,
                secret,
            });
            show_desktop_page(handle, "link=pair");
        }
        Ok(DeepLink::Auth { .. }) => {
            // Native OIDC sign-in completes here once the server offers
            // `client=native` (API-102).
            let _ = handle.emit("bonnyread-auth-link", ());
            show_main(handle);
        }
        Ok(DeepLink::Open) => show_main(handle),
        Err(_) => {}
    }
}

pub(crate) fn setup(app: &mut tauri::App) -> tauri::Result<()> {
    let handle = app.handle().clone();

    // Closing the window keeps the app in the tray, so notifications keep
    // arriving while it runs.
    if let Some(window) = app.get_webview_window("main") {
        let hidden = window.clone();
        window.on_window_event(move |event| {
            if let WindowEvent::CloseRequested { api, .. } = event {
                api.prevent_close();
                let _ = hidden.hide();
            }
        });
    }

    let open = MenuItem::with_id(app, "open", "Open Bonnyread", true, None::<&str>)?;
    let browser = MenuItem::with_id(app, "browser", "Open in browser", true, None::<&str>)?;
    let start = MenuItem::with_id(app, "start", "Start local service", true, None::<&str>)?;
    let stop = MenuItem::with_id(app, "stop", "Stop local service", true, None::<&str>)?;
    let separator = PredefinedMenuItem::separator(app)?;
    let quit = MenuItem::with_id(app, "quit", "Quit", true, None::<&str>)?;
    // DEP-003: the elevated helper for the LAN access firewall rule.
    let firewall = MenuItem::with_id(
        app,
        "firewall",
        "Update Windows Firewall for LAN access",
        true,
        None::<&str>,
    )?;
    let menu = if cfg!(windows) {
        Menu::with_items(
            app,
            &[
                &open, &browser, &separator, &start, &stop, &firewall, &separator, &quit,
            ],
        )?
    } else {
        Menu::with_items(
            app,
            &[
                &open, &browser, &separator, &start, &stop, &separator, &quit,
            ],
        )?
    };
    let mut tray = TrayIconBuilder::with_id("main")
        .tooltip("Bonnyread")
        .menu(&menu)
        .on_menu_event(|handle, event| match event.id.as_ref() {
            "open" => show_main(handle),
            "browser" => {
                let handle = handle.clone();
                tauri::async_runtime::spawn(async move { open_active_in_browser(&handle).await });
            }
            "start" | "stop" => {
                let handle = handle.clone();
                let start = event.id.as_ref() == "start";
                tauri::async_runtime::spawn(async move {
                    let app = handle.state::<App>();
                    let result = match &app.first_run {
                        Some(first_run) if start => first_run.ensure_service(false).await.map(drop),
                        Some(first_run) => first_run.service.stop().await,
                        None => Ok(()),
                    };
                    if let Err(err) = result {
                        notify(&handle, "Bonnyread service", &err.to_string());
                    }
                });
            }
            "firewall" => {
                let handle = handle.clone();
                tauri::async_runtime::spawn(async move { sync_lan(&handle, true).await });
            }
            "quit" => handle.exit(0),
            _ => {}
        });
    if let Some(icon) = app.default_window_icon() {
        tray = tray.icon(icon.clone());
    }
    tray.build(app)?;

    // bonnyread:// links (API-083). Linux and Windows register the scheme at
    // runtime for unpackaged builds; installers register it permanently.
    #[cfg(any(windows, target_os = "linux"))]
    let _ = app.deep_link().register_all();
    let links_handle = handle.clone();
    app.deep_link().on_open_url(move |event| {
        for url in event.urls() {
            handle_link(&links_handle, &url);
        }
    });
    if let Ok(Some(urls)) = app.deep_link().get_current() {
        for url in urls {
            handle_link(&handle, &url);
        }
    }
    Ok(())
}

async fn open_active_in_browser(handle: &AppHandle) {
    let app = handle.state::<App>();
    let url = app
        .profiles
        .active()
        .ok()
        .flatten()
        .and_then(|p| p.urls.first().cloned());
    if let Some(url) = url
        .and_then(|u| Url::parse(&u).ok())
        .filter(|u| matches!(u.scheme(), "http" | "https"))
    {
        let _ = handle.opener().open_url(url.as_str(), None::<&str>);
    }
}

fn notify(handle: &AppHandle, title: &str, body: &str) {
    let _ = handle
        .notification()
        .builder()
        .title(title)
        .body(body)
        .show();
}

/// Streams events for OS notifications while connected (API-083).
pub(crate) fn start_notifier(handle: &AppHandle, app: &App, client: Arc<NativeClient>) {
    let handle = handle.clone();
    let task = tauri::async_runtime::spawn(async move {
        let (tx, mut rx) = tokio::sync::mpsc::channel(256);
        let stream = tauri::async_runtime::spawn(async move {
            let _ = events::run(&client, "/api/v1/events", None, tx).await;
        });
        let mut notifier = Notifier::default();
        let first = handle.clone();
        tauri::async_runtime::spawn(async move { sync_lan(&first, false).await });
        while let Some(message) = rx.recv().await {
            if let StreamMessage::Event { event, data, .. } = message {
                if is_lan_change(&event, &data) {
                    let handle = handle.clone();
                    tauri::async_runtime::spawn(async move { sync_lan(&handle, false).await });
                }
                if let Some(notice) = notifier.on_event(&event, &data) {
                    notify(&handle, &notice.title, &notice.body);
                }
            }
        }
        stream.abort();
    });
    if let Some(previous) = app.notifier.lock().unwrap().replace(task) {
        previous.abort();
    }
}

pub(crate) fn stop_notifier(app: &App) {
    if let Some(task) = app.notifier.lock().unwrap().take() {
        task.abort();
    }
}

/// Stops the local service (API-083, API-104).
#[tauri::command]
pub(crate) async fn stop_service(app: State<'_, App>) -> Result<(), CommandError> {
    match &app.first_run {
        Some(first_run) => Ok(first_run.service.stop().await?),
        None => Ok(()),
    }
}

fn is_lan_change(event: &str, data: &str) -> bool {
    event == "resource.changed"
        && serde_json::from_str::<serde_json::Value>(data)
            .is_ok_and(|v| v["resource"] == "lan_access")
}

/// Follows "Allow access from other devices" on the local server (DEP-003):
/// refreshes the local profile's URLs and pin from the local endpoint, and
/// on Windows adds or removes the firewall rule with the elevated helper.
/// An automatic attempt is made once per state, so a declined UAC prompt
/// is not repeated; the tray item retries on demand.
pub(crate) async fn sync_lan(handle: &AppHandle, forced: bool) {
    let app = handle.state::<App>();
    let Some(first_run) = &app.first_run else {
        return;
    };
    let Some(client) = app.client().await else {
        return;
    };
    let local = app.profiles.local().ok().flatten();
    if local.as_ref().map(|p| p.server_id) != Some(client.server_id()) {
        return;
    }
    if let Ok(server) = discovery::local_server(&first_run.local).await {
        if server.server_id == client.server_id() {
            let _ = discovery::refresh_local_profile(&app.profiles, &server);
        }
    }
    // Reading the state needs system:read, which not every user holds.
    let Ok(access) = lan::status(&client).await else {
        return;
    };
    let want = access.available && access.enabled;
    {
        let mut last = app.firewall_attempt.lock().unwrap();
        if !forced && *last == Some(want) {
            return;
        }
        *last = Some(want);
    }
    match lan::reconcile_firewall(&first_run.service, &access).await {
        Ok(FirewallState::NotNeeded) => {}
        Ok(state) => {
            if forced {
                let text = if state == FirewallState::Present {
                    "Other devices on private networks can reach this server."
                } else {
                    "The LAN access firewall rule is removed."
                };
                notify(handle, "Bonnyread firewall", text);
            }
        }
        Err(err) => notify(
            handle,
            "Bonnyread firewall",
            &format!("The firewall rule could not be updated: {err}"),
        ),
    }
}

/// Servers this app can add (API-089): the local server, then servers
/// advertising on the LAN. LAN fingerprints are shown for comparison
/// before they are pinned.
#[tauri::command]
pub(crate) async fn discover_servers(
    app: State<'_, App>,
) -> Result<Vec<discovery::Candidate>, CommandError> {
    let local = app.first_run.as_ref().map(|f| &f.local);
    Ok(discovery::candidates(local, std::time::Duration::from_secs(3)).await)
}
