//! Detects, installs and starts the local core through `bonnyread service`
//! (13-deployment.md DEP-030..DEP-037). The desktop app never writes service
//! definitions itself (DEP-032).

use std::{
    ffi::OsString,
    path::{Path, PathBuf},
    time::Duration,
};

use bonnyread_local_pairing::ServiceId;
use serde::Serialize;
use tokio::{process::Command, time::timeout};

use crate::Error;

const COMMAND_TIMEOUT: Duration = Duration::from_secs(120);

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum ServiceState {
    NotInstalled,
    Stopped,
    Running,
}

/// The Windows firewall rule for LAN access (DEP-003).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum FirewallState {
    Present,
    Absent,
    /// Not Windows: no rule is added.
    NotNeeded,
}

/// How privileged service commands run.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Elevation {
    /// The process is already privileged enough (an installer, an elevated
    /// Windows session or a user-scope service).
    None,
    /// `sudo -n`: headless runs with non-interactive sudo.
    Sudo,
    /// Linux desktops: polkit's graphical prompt.
    Pkexec,
    /// macOS: the administrator prompt of `osascript`.
    MacAdmin,
    /// Windows: a UAC prompt through `Start-Process -Verb RunAs`.
    WindowsRunAs,
}

impl Elevation {
    /// The interactive default for this platform.
    pub fn interactive() -> Self {
        if cfg!(windows) {
            Self::WindowsRunAs
        } else if cfg!(target_os = "macos") {
            Self::MacAdmin
        } else {
            Self::Pkexec
        }
    }
}

/// Install-time settings. The desktop app and the core are installed
/// together (API-085, DEP-030), so the core binary sits beside the app.
#[derive(Clone, Debug)]
pub struct ServiceInstall {
    /// `--scope`; `None` uses the core's default.
    pub scope: Option<String>,
    /// `--data`; `None` uses the core's default.
    pub data_dir: Option<PathBuf>,
    /// `--grant-pairing` principals (Linux and Windows; macOS uses the
    /// `bonnyread` group instead).
    pub grant_pairing: Vec<String>,
    /// `--env KEY=VALUE` bootstrap configuration.
    pub env: Vec<String>,
}

impl Default for ServiceInstall {
    fn default() -> Self {
        Self {
            // The macOS LaunchAgent has no local endpoint yet (OPN-023), so
            // the desktop installs the system LaunchDaemon everywhere.
            scope: Some("system".into()),
            data_dir: None,
            grant_pairing: Vec::new(),
            env: Vec::new(),
        }
    }
}

#[derive(Clone, Debug)]
pub struct ServiceControl {
    binary: PathBuf,
    elevation: Elevation,
    scope: Option<String>,
}

impl ServiceControl {
    pub fn new(
        binary: PathBuf,
        elevation: Elevation,
        scope: Option<String>,
    ) -> Result<Self, Error> {
        if !binary.is_absolute() {
            return Err(Error::Service(
                "the core binary path must be absolute".into(),
            ));
        }
        Ok(Self {
            binary,
            elevation,
            scope,
        })
    }

    /// The core shipped beside this executable.
    pub fn bundled_binary() -> Option<PathBuf> {
        let exe = std::env::current_exe().ok()?;
        let name = if cfg!(windows) {
            "bonnyread.exe"
        } else {
            "bonnyread"
        };
        let candidate = exe.parent()?.join(name);
        candidate.is_file().then_some(candidate)
    }

    pub fn binary(&self) -> &Path {
        &self.binary
    }

    fn scope_args(&self) -> Vec<OsString> {
        match &self.scope {
            Some(scope) => vec!["--scope".into(), scope.into()],
            None => Vec::new(),
        }
    }

    pub async fn status(&self) -> Result<ServiceState, Error> {
        let mut args: Vec<OsString> = vec!["service".into(), "status".into()];
        args.extend(self.scope_args());
        let output = self.run(Elevation::None, args).await?;
        match output.trim() {
            "not installed" => Ok(ServiceState::NotInstalled),
            "stopped" => Ok(ServiceState::Stopped),
            "running" => Ok(ServiceState::Running),
            other => Err(Error::Service(format!(
                "unexpected service status {other:?}"
            ))),
        }
    }

    pub async fn install(&self, install: &ServiceInstall) -> Result<(), Error> {
        let mut args: Vec<OsString> = vec!["service".into(), "install".into()];
        args.extend(self.scope_args());
        if let Some(dir) = &install.data_dir {
            args.extend(["--data".into(), dir.into()]);
        }
        for grant in &install.grant_pairing {
            args.extend(["--grant-pairing".into(), grant.into()]);
        }
        for entry in &install.env {
            args.extend(["--env".into(), entry.into()]);
        }
        self.run(self.elevation, args).await.map(drop)
    }

    pub async fn start(&self) -> Result<(), Error> {
        self.control("start").await
    }

    pub async fn stop(&self) -> Result<(), Error> {
        self.control("stop").await
    }

    pub async fn uninstall(&self) -> Result<(), Error> {
        self.control("uninstall").await
    }

    /// `bonnyread firewall status`: the Windows LAN access rule (DEP-003).
    /// Reading rules needs no elevation.
    pub async fn firewall_status(&self) -> Result<FirewallState, Error> {
        let output = self
            .run(Elevation::None, vec!["firewall".into(), "status".into()])
            .await?;
        match output.trim() {
            "present" => Ok(FirewallState::Present),
            "absent" => Ok(FirewallState::Absent),
            "not-needed" => Ok(FirewallState::NotNeeded),
            other => Err(Error::Service(format!(
                "unexpected firewall status {other:?}"
            ))),
        }
    }

    /// Adds or removes the rule through the elevated helper (a UAC prompt
    /// in the desktop app).
    pub async fn firewall_apply(&self, allow: bool, port: u16) -> Result<(), Error> {
        let action = if allow { "add" } else { "remove" };
        let args: Vec<OsString> = vec![
            "firewall".into(),
            action.into(),
            "--port".into(),
            port.to_string().into(),
        ];
        self.run(self.elevation, args).await.map(drop)
    }

    async fn control(&self, action: &str) -> Result<(), Error> {
        let mut args: Vec<OsString> = vec!["service".into(), action.into()];
        args.extend(self.scope_args());
        // DEP-031 grants the installing user start and stop rights; until the
        // installers do that, start and stop use the same elevation.
        self.run(self.elevation, args).await.map(drop)
    }

    async fn run(&self, elevation: Elevation, args: Vec<OsString>) -> Result<String, Error> {
        let mut command = elevated(elevation, &self.binary, &args);
        command.kill_on_drop(true);
        let output = timeout(COMMAND_TIMEOUT, command.output())
            .await
            .map_err(|_| Error::Service("the service command timed out".into()))?
            .map_err(|err| Error::Service(format!("run {}: {err}", self.binary.display())))?;
        let stdout = String::from_utf8_lossy(&output.stdout).into_owned();
        if !output.status.success() {
            let stderr = String::from_utf8_lossy(&output.stderr);
            return Err(Error::Service(format!(
                "bonnyread {} failed ({}): {}",
                args.iter()
                    .take(2)
                    .map(|a| a.to_string_lossy())
                    .collect::<Vec<_>>()
                    .join(" "),
                output.status,
                stderr.trim()
            )));
        }
        Ok(stdout)
    }
}

fn elevated(elevation: Elevation, binary: &Path, args: &[OsString]) -> Command {
    match elevation {
        Elevation::None => {
            let mut command = Command::new(binary);
            command.args(args);
            command
        }
        Elevation::Sudo => {
            let mut command = Command::new("sudo");
            command.arg("-n").arg("--").arg(binary).args(args);
            command
        }
        Elevation::Pkexec => {
            let mut command = Command::new("pkexec");
            command.arg(binary).args(args);
            command
        }
        Elevation::MacAdmin => {
            let line = std::iter::once(binary.as_os_str())
                .chain(args.iter().map(OsString::as_os_str))
                .map(|arg| shell_quote(&arg.to_string_lossy()))
                .collect::<Vec<_>>()
                .join(" ");
            let script = format!(
                "do shell script \"{}\" with administrator privileges",
                line.replace('\\', "\\\\").replace('"', "\\\"")
            );
            let mut command = Command::new("/usr/bin/osascript");
            command.arg("-e").arg(script);
            command
        }
        Elevation::WindowsRunAs => {
            // Start-Process cannot capture output from an elevated child; the
            // exit code is enough for install, start and stop.
            let list = args
                .iter()
                .map(|arg| format!("'{}'", arg.to_string_lossy().replace('\'', "''")))
                .collect::<Vec<_>>()
                .join(",");
            let script = format!(
                "$p = Start-Process -FilePath '{}' -ArgumentList {} -Verb RunAs -Wait -PassThru -WindowStyle Hidden; exit $p.ExitCode",
                binary.to_string_lossy().replace('\'', "''"),
                list
            );
            let mut command = Command::new("powershell.exe");
            command.args(["-NoProfile", "-NonInteractive", "-Command", &script]);
            command
        }
    }
}

fn shell_quote(value: &str) -> String {
    format!("'{}'", value.replace('\'', "'\\''"))
}

/// Where the core's local endpoint lives and which account must serve it
/// (API-091, API-095). Resolve the account from the OS, never from the
/// endpoint.
#[derive(Clone, Debug)]
pub struct LocalTarget {
    pub endpoint: PathBuf,
    pub account_name: String,
}

impl LocalTarget {
    /// The system service's endpoint for the given data directory (or the
    /// core's default one).
    pub fn system_default(data_dir: Option<&Path>) -> Self {
        if cfg!(windows) {
            return Self {
                endpoint: PathBuf::from(r"\\.\pipe\bonnyread"),
                account_name: r"NT SERVICE\bonnyread".into(),
            };
        }
        let (default_data, account) = if cfg!(target_os = "macos") {
            ("/Library/Application Support/bonnyread", "_bonnyread")
        } else {
            ("/var/lib/bonnyread", "bonnyread")
        };
        let data = data_dir
            .map(Path::to_path_buf)
            .unwrap_or_else(|| default_data.into());
        Self {
            endpoint: data.join("state").join("run").join("bonnyread.sock"),
            account_name: account.into(),
        }
    }

    pub fn service_account(&self) -> Result<ServiceId, Error> {
        bonnyread_local_pairing::service_account(&self.account_name).map_err(Error::Pairing)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn default_targets() {
        let target = LocalTarget::system_default(None);
        if cfg!(windows) {
            assert_eq!(target.endpoint, PathBuf::from(r"\\.\pipe\bonnyread"));
        } else if cfg!(target_os = "macos") {
            assert_eq!(
                target.endpoint,
                PathBuf::from("/Library/Application Support/bonnyread/state/run/bonnyread.sock")
            );
        } else {
            assert_eq!(
                target.endpoint,
                PathBuf::from("/var/lib/bonnyread/state/run/bonnyread.sock")
            );
            let custom = LocalTarget::system_default(Some(Path::new("/srv/br")));
            assert_eq!(
                custom.endpoint,
                PathBuf::from("/srv/br/state/run/bonnyread.sock")
            );
        }
    }

    #[test]
    fn mac_admin_script_quotes_arguments() {
        let command = elevated(
            Elevation::MacAdmin,
            Path::new("/Applications/Bonnyread.app/Contents/MacOS/bonnyread"),
            &[
                "service".into(),
                "install".into(),
                "--env".into(),
                "A=it's \"x\"".into(),
            ],
        );
        let args: Vec<_> = command
            .as_std()
            .get_args()
            .map(|a| a.to_string_lossy().into_owned())
            .collect();
        assert_eq!(args[0], "-e");
        assert!(args[1].starts_with(
            "do shell script \"'/Applications/Bonnyread.app/Contents/MacOS/bonnyread' 'service'"
        ));
        assert!(args[1].contains(r#"'A=it'\\''s \"x\"'"#), "{}", args[1]);
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn status_parses_core_output() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let fake = dir.path().join("bonnyread");
        std::fs::write(
            &fake,
            "#!/bin/sh\n[ \"$1 $2 $3 $4\" = 'service status --scope system' ] && echo stopped\n",
        )
        .unwrap();
        std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        let control = ServiceControl::new(fake, Elevation::None, Some("system".into())).unwrap();
        assert_eq!(control.status().await.unwrap(), ServiceState::Stopped);
    }
}
