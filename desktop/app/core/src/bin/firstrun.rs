//! Headless E1.8 first run, for CI and support. It performs the same steps as
//! the desktop app's first-run screen against the real service manager:
//! detect or install the service with `bonnyread service`, pair over the
//! local socket or named pipe, create the Owner, save the profile and the
//! device credential, then call the authenticated API through the native
//! transport with the stored credential.
//!
//! The Owner password is read from an environment variable so it never
//! appears in the process list.

use std::{path::PathBuf, process::ExitCode, sync::Arc};

use bonnyread_desktop_core::{
    CredentialStore, Elevation, FirstRun, Keychain, LocalTarget, MemoryStore, NativeClient,
    ProfileStore, ServiceControl, ServiceInstall, ServiceState, Step,
};
use bonnyread_local_pairing::{LocalPairing, PairingError};
use serde_json::Value;

const USAGE: &str = "usage: bonnyread-desktop-firstrun --core PATH --config-dir DIR --username NAME --password-env VAR
  [--elevation none|sudo] [--scope system|user] [--data DIR] [--endpoint PATH] [--service-account NAME]
  [--grant-pairing USER]... [--env KEY=VALUE]... [--credentials keychain|memory] [--device NAME] [--check-lan] [--uninstall]";

struct Args {
    core: PathBuf,
    config_dir: PathBuf,
    username: String,
    password: String,
    elevation: Elevation,
    scope: Option<String>,
    data: Option<PathBuf>,
    endpoint: Option<PathBuf>,
    service_account: Option<String>,
    grants: Vec<String>,
    env: Vec<String>,
    keychain: bool,
    device: String,
    check_lan: bool,
    uninstall: bool,
}

fn parse() -> Result<Args, String> {
    let mut args = std::env::args().skip(1);
    let (mut core, mut config_dir, mut username, mut password_env) = (None, None, None, None);
    let mut parsed = Args {
        core: PathBuf::new(),
        config_dir: PathBuf::new(),
        username: String::new(),
        password: String::new(),
        elevation: Elevation::None,
        scope: Some("system".into()),
        data: None,
        endpoint: None,
        service_account: None,
        grants: Vec::new(),
        env: Vec::new(),
        keychain: true,
        device: "Bonnyread desktop (first-run check)".into(),
        check_lan: false,
        uninstall: false,
    };
    while let Some(flag) = args.next() {
        let mut value = || {
            args.next()
                .ok_or_else(|| format!("{flag} needs a value\n{USAGE}"))
        };
        match flag.as_str() {
            "--core" => core = Some(PathBuf::from(value()?)),
            "--config-dir" => config_dir = Some(PathBuf::from(value()?)),
            "--username" => username = Some(value()?),
            "--password-env" => password_env = Some(value()?),
            "--elevation" => {
                parsed.elevation = match value()?.as_str() {
                    "none" => Elevation::None,
                    "sudo" => Elevation::Sudo,
                    other => return Err(format!("unknown elevation {other}")),
                }
            }
            "--scope" => parsed.scope = Some(value()?),
            "--data" => parsed.data = Some(PathBuf::from(value()?)),
            "--endpoint" => parsed.endpoint = Some(PathBuf::from(value()?)),
            "--service-account" => parsed.service_account = Some(value()?),
            "--grant-pairing" => parsed.grants.push(value()?),
            "--env" => parsed.env.push(value()?),
            "--credentials" => {
                parsed.keychain = match value()?.as_str() {
                    "keychain" => true,
                    "memory" => false,
                    other => return Err(format!("unknown credential store {other}")),
                }
            }
            "--device" => parsed.device = value()?,
            "--uninstall" => parsed.uninstall = true,
            "--check-lan" => parsed.check_lan = true,
            _ => return Err(USAGE.into()),
        }
    }
    parsed.core = core.ok_or(USAGE)?;
    parsed.config_dir = config_dir.ok_or(USAGE)?;
    parsed.username = username.ok_or(USAGE)?;
    let var = password_env.ok_or(USAGE)?;
    parsed.password =
        std::env::var(&var).map_err(|_| format!("set {var} to the Owner password"))?;
    Ok(parsed)
}

macro_rules! step {
    ($($arg:tt)*) => { eprintln!("first-run: {}", format!($($arg)*)) };
}

#[path = "firstrun/lan.rs"]
mod lan;

#[tokio::main]
async fn main() -> ExitCode {
    let args = match parse() {
        Ok(args) => args,
        Err(message) => {
            eprintln!("{message}");
            return ExitCode::from(2);
        }
    };
    match run(&args).await {
        Ok(()) => {
            step!("E1.8 first run passed");
            ExitCode::SUCCESS
        }
        Err(message) => {
            eprintln!("first-run: FAILED: {message}");
            ExitCode::FAILURE
        }
    }
}

async fn run(args: &Args) -> Result<(), String> {
    let mut local = LocalTarget::system_default(args.data.as_deref());
    if let Some(endpoint) = &args.endpoint {
        local.endpoint = endpoint.clone();
    }
    if let Some(account) = &args.service_account {
        local.account_name = account.clone();
    }
    let credentials: Arc<dyn CredentialStore> = if args.keychain {
        Arc::new(Keychain)
    } else {
        Arc::new(MemoryStore::default())
    };
    let profiles = Arc::new(ProfileStore::new(&args.config_dir));
    let service = ServiceControl::new(args.core.clone(), args.elevation, args.scope.clone())
        .map_err(|e| e.to_string())?;
    let first_run = FirstRun {
        service: service.clone(),
        install: ServiceInstall {
            scope: args.scope.clone(),
            data_dir: args.data.clone(),
            grant_pairing: args.grants.clone(),
            env: args.env.clone(),
        },
        local: local.clone(),
        profiles: profiles.clone(),
        credentials: credentials.clone(),
        device_name: args.device.clone(),
    };

    let mut result = flow(args, &first_run, &local, &profiles, credentials.as_ref()).await;
    if result.is_ok() && args.check_lan {
        result = lan::check(
            args,
            &first_run,
            &service,
            &local,
            &profiles,
            credentials.as_ref(),
        )
        .await;
    }
    if args.uninstall {
        step!("uninstalling the service");
        if let Err(err) = service.uninstall().await {
            step!("uninstall failed: {err}");
        }
        if let Some(profile) = profiles.local().ok().flatten() {
            let _ = credentials.delete(profile.server_id);
        }
    }
    result
}

async fn flow(
    args: &Args,
    first_run: &FirstRun,
    local: &LocalTarget,
    profiles: &ProfileStore,
    credentials: &dyn CredentialStore,
) -> Result<(), String> {
    let detected = first_run
        .service
        .status()
        .await
        .map_err(|e| e.to_string())?;
    step!("detected service state: {detected:?}");
    let state = first_run
        .ensure_service(true)
        .await
        .map_err(|e| e.to_string())?;
    step!("service state after install/start: {state:?}");
    if state != ServiceState::Running {
        return Err(format!("the service is {state:?}, not running"));
    }
    first_run
        .wait_for_endpoint()
        .await
        .map_err(|e| e.to_string())?;
    step!(
        "local endpoint {} answers as {}",
        local.endpoint.display(),
        local.account_name
    );

    // API-095: a client expecting another account must refuse this endpoint.
    let account = local.service_account().map_err(|e| e.to_string())?;
    let impostor = LocalPairing::new(local.endpoint.clone(), other_account(&account), None)
        .map_err(|e| e.to_string())?;
    match impostor.probe().await {
        Err(PairingError::UnverifiedPeer) => step!("a mismatched service account is refused"),
        other => {
            return Err(format!(
                "expected UnverifiedPeer for a wrong service account, got {:?}",
                other.map(|s| s.server_id)
            ))
        }
    }

    let profile = match first_run.begin().await.map_err(|e| e.to_string())? {
        Step::CreateOwner(pending) => {
            step!(
                "server {} has no Owner; creating {}",
                pending.server().server_id,
                args.username
            );
            let (profile, codes) = first_run
                .complete_owner(pending, &args.username, &args.password)
                .await
                .map_err(|e| e.to_string())?;
            step!("Owner created; {} recovery codes to display", codes.len());
            profile
        }
        Step::Paired(profile) => {
            step!("already set up; paired as the linked user");
            profile
        }
        Step::SignIn(server) => {
            return Err(format!(
                "server {} asks for a normal sign-in: this OS account is not linked",
                server.server_id
            ))
        }
    };
    step!(
        "profile saved: {} {:?} ({})",
        profile.server_id,
        profile.urls,
        profiles.path().display()
    );
    if profiles
        .active()
        .map_err(|e| e.to_string())?
        .map(|p| p.server_id)
        != Some(profile.server_id)
    {
        return Err("the new profile is not active".into());
    }

    check_owner(&profile, credentials, &args.username).await?;

    // API-097: the linked OS account pairs again without a password.
    match first_run.begin().await.map_err(|e| e.to_string())? {
        Step::Paired(again) if again.server_id == profile.server_id => {
            step!("second local pairing returned a device credential for the linked Owner");
            check_owner(&again, credentials, &args.username).await?;
            check_events(&again, credentials).await?;
            check_native_password(args, &again, profiles, credentials).await?;
        }
        Step::Paired(_) => return Err("second pairing returned another server".into()),
        Step::CreateOwner(_) => return Err("the Owner form was offered twice (IAM-002)".into()),
        Step::SignIn(_) => return Err("the linked OS account was asked to sign in".into()),
    }
    Ok(())
}

/// Native password sign-in over the server's HTTP address (API-102), as
/// the app's "add server by URL" screen does for an unlinked OS account.
async fn check_native_password(
    args: &Args,
    profile: &bonnyread_desktop_core::ServerProfile,
    profiles: &ProfileStore,
    credentials: &dyn CredentialStore,
) -> Result<(), String> {
    use bonnyread_desktop_core::{signin, Error, PasswordStep, SignInTarget};
    let target = SignInTarget::find(
        &profile.urls,
        Some(profile.server_id),
        profile.cert_fingerprint.as_deref(),
    )
    .await
    .map_err(|e| e.to_string())?;
    match signin::password(
        &target,
        &args.username,
        "not the password at all",
        &args.device,
    )
    .await
    {
        Err(Error::Refused { code, .. }) if code == "invalid_credentials" => {
            step!("native sign-in with a wrong password is refused")
        }
        Err(other) => return Err(format!("wrong password: unexpected error {other:?}")),
        Ok(_) => return Err("a wrong password signed in".into()),
    }
    let credential = match signin::password(&target, &args.username, &args.password, &args.device)
        .await
        .map_err(|e| e.to_string())?
    {
        PasswordStep::Device(credential) => credential,
        PasswordStep::Totp { .. } => return Err("the Owner was asked for TOTP".into()),
    };
    let saved = target
        .save(profiles, credentials, &credential)
        .map_err(|e| e.to_string())?;
    step!("native password sign-in returned a device credential");
    check_owner(&saved, credentials, &args.username).await
}

/// Opens the event stream with the device bearer (API-067) and waits for
/// the connection, as the app's EventSource shim does.
async fn check_events(
    profile: &bonnyread_desktop_core::ServerProfile,
    credentials: &dyn CredentialStore,
) -> Result<(), String> {
    use bonnyread_desktop_core::events::{self, StreamMessage};
    let client = NativeClient::connect(profile, credentials)
        .await
        .map_err(|e| e.to_string())?;
    let (tx, mut rx) = tokio::sync::mpsc::channel(16);
    let task = tokio::spawn(async move { events::run(&client, "/api/v1/events", None, tx).await });
    let first = tokio::time::timeout(std::time::Duration::from_secs(15), rx.recv()).await;
    task.abort();
    match first {
        Ok(Some(StreamMessage::Open)) => {
            step!("event stream opened with the device credential");
            Ok(())
        }
        other => Err(format!("event stream did not open: {other:?}")),
    }
}

/// Calls the authenticated API through the native transport with the
/// stored credential, as the embedded web UI does.
async fn check_owner(
    profile: &bonnyread_desktop_core::ServerProfile,
    credentials: &dyn CredentialStore,
    username: &str,
) -> Result<(), String> {
    let client = NativeClient::connect(profile, credentials)
        .await
        .map_err(|e| e.to_string())?;
    let response = client
        .request("GET", "/api/v1/auth/me", &[], Vec::new())
        .await
        .map_err(|e| e.to_string())?;
    if response.status != 200 {
        return Err(format!("GET /api/v1/auth/me returned {}", response.status));
    }
    let me: Value = serde_json::from_slice(&response.body).map_err(|e| e.to_string())?;
    let ok = me["credentialKind"] == "device"
        && me["user"]["username"] == username
        && me["user"]["role"] == "owner";
    if !ok {
        return Err(format!("unexpected principal {me}"));
    }
    step!(
        "GET {}api/v1/auth/me as the Owner's device: 200",
        client.base()
    );
    Ok(())
}

#[cfg(unix)]
fn other_account(account: &u32) -> u32 {
    if *account == 0 {
        1
    } else {
        0
    }
}

#[cfg(windows)]
fn other_account(account: &String) -> String {
    // LocalSystem, or the built-in Administrators group if that is the service.
    if account == "S-1-5-18" {
        "S-1-5-32-544".into()
    } else {
        "S-1-5-18".into()
    }
}
