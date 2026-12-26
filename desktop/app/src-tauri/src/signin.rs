//! Native sign-in screens (API-102): password with the TOTP step, or OIDC
//! in the system browser. Secrets stay in Rust: the TOTP challenge, the
//! PKCE verifier and the device credential never reach the webview.

use std::sync::Arc;

use bonnyread_desktop_core::{
    signin, Error, OidcProvider, OidcSignIn, PasswordStep, ServerProfile, SignInTarget,
};
use serde::Serialize;
use tauri::State;
use tauri_plugin_opener::OpenerExt;
use tokio::sync::Notify;
use uuid::Uuid;
use zeroize::Zeroizing;

use crate::{fail, App, Result};

/// The server chosen on the sign-in screen and the step it is at.
pub(crate) struct Session {
    target: SignInTarget,
    challenge: Option<Zeroizing<String>>,
    /// Ends a browser sign-in that is waiting for its redirect.
    cancel: Arc<Notify>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct SignInOptions {
    server_id: Uuid,
    name: String,
    methods: Vec<String>,
    oidc_providers: Vec<OidcProvider>,
}

/// Checks a server for sign-in: by URL (the "Add a server" screen) or, for
/// an OS account not linked to a user, the local server's HTTP addresses
/// with its known ID (flow F4).
#[tauri::command]
pub(crate) async fn signin_probe(
    app: State<'_, App>,
    urls: Vec<String>,
    server_id: Option<Uuid>,
    fingerprint: Option<String>,
    local: bool,
) -> Result<SignInOptions> {
    let fingerprint = fingerprint.filter(|f| !f.trim().is_empty());
    if urls.is_empty() || (local && server_id.is_none()) {
        return Err(Error::InvalidUrl.into());
    }
    let mut target = SignInTarget::find(&urls, server_id, fingerprint.as_deref()).await?;
    target.local = local;
    let options = SignInOptions {
        server_id: target.meta.server_id,
        name: target.meta.name.clone(),
        methods: target.meta.sign_in_methods.clone(),
        oidc_providers: target.meta.oidc_providers.clone(),
    };
    if let Some(old) = app.signin.lock().await.replace(Session {
        target,
        challenge: None,
        cancel: Arc::new(Notify::new()),
    }) {
        old.cancel.notify_one();
    }
    Ok(options)
}

#[derive(Serialize)]
#[serde(tag = "step", rename_all = "kebab-case")]
pub(crate) enum SignInStep {
    Totp,
    Done { profile: ServerProfile },
}

fn target(session: &Option<Session>) -> Result<SignInTarget> {
    session
        .as_ref()
        .map(|s| s.target.clone())
        .ok_or_else(|| fail("no-signin", "Choose the server again."))
}

#[tauri::command]
pub(crate) async fn signin_password(
    app: State<'_, App>,
    username: String,
    password: Zeroizing<String>,
) -> Result<SignInStep> {
    let target = target(&*app.signin.lock().await)?;
    match signin::password(&target, &username, &password, &app.device_name).await? {
        PasswordStep::Device(credential) => finish(&app, &target, &credential).await,
        PasswordStep::Totp { challenge } => {
            let mut session = app.signin.lock().await;
            match session.as_mut() {
                Some(s) if s.target.meta.server_id == target.meta.server_id => {
                    s.challenge = Some(challenge);
                    Ok(SignInStep::Totp)
                }
                _ => Err(fail("no-signin", "Choose the server again.")),
            }
        }
    }
}

#[tauri::command]
pub(crate) async fn signin_totp(
    app: State<'_, App>,
    code: Zeroizing<String>,
    recovery: bool,
) -> Result<SignInStep> {
    let (target, challenge) = {
        let session = app.signin.lock().await;
        let challenge = session
            .as_ref()
            .and_then(|s| s.challenge.clone())
            .ok_or_else(|| fail("no-signin", "Sign in with your password again."))?;
        (target(&session)?, challenge)
    };
    let credential = signin::totp(&target, &challenge, &code, recovery, &app.device_name).await?;
    finish(&app, &target, &credential).await
}

/// Opens the provider sign-in in the system browser and waits for the
/// redirect to the loopback listener (RFC 8252).
#[tauri::command]
pub(crate) async fn signin_oidc(
    handle: tauri::AppHandle,
    app: State<'_, App>,
    slug: String,
) -> Result<SignInStep> {
    let (target, cancel) = {
        let session = app.signin.lock().await;
        let cancel = session
            .as_ref()
            .map(|s| s.cancel.clone())
            .ok_or_else(|| fail("no-signin", "Choose the server again."))?;
        (target(&session)?, cancel)
    };
    let oidc = OidcSignIn::start(target.clone(), &slug).await?;
    handle
        .opener()
        .open_url(oidc.start_url.as_str(), None::<&str>)
        .map_err(|e| fail("error", &e.to_string()))?;
    let code = tokio::select! {
        code = oidc.wait(signin::OIDC_WAIT) => code?,
        () = cancel.notified() => return Err(fail("cancelled", "Sign-in cancelled.")),
    };
    let credential = oidc.exchange(&code, &app.device_name).await?;
    finish(&app, &target, &credential).await
}

#[tauri::command]
pub(crate) async fn signin_cancel(app: State<'_, App>) -> Result<()> {
    if let Some(session) = app.signin.lock().await.take() {
        session.cancel.notify_one();
    }
    Ok(())
}

async fn finish(app: &App, target: &SignInTarget, credential: &str) -> Result<SignInStep> {
    let profile = target.save(&app.profiles, app.credentials.as_ref(), credential)?;
    app.signin.lock().await.take();
    Ok(SignInStep::Done { profile })
}
