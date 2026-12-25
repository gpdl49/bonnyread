// Package service installs and controls the Bonnyread core as an OS service
// (13-deployment.md DEP-030..DEP-037): Windows SCM, systemd and launchd
// through kardianos/service. Installers call `bonnyread service install`;
// nothing else writes service definitions (DEP-032).
//
// NewPlan is pure: it turns the command-line options and a description of
// the host into the service definition, so every platform's layout is tested
// on every platform. The OS-specific steps (data directory ownership and
// ACLs) run only in Install.
package service

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	kservice "github.com/kardianos/service"
)

// Name is the service name on every OS: the Windows service and its virtual
// account (NT SERVICE\bonnyread), the systemd unit and the launchd label.
const Name = "bonnyread"

// Scope selects a machine-wide service or one for the current user.
type Scope string

const (
	// ScopeSystem is a Windows service, a systemd system unit or a launchd
	// LaunchDaemon. It keeps running when the user logs out.
	ScopeSystem Scope = "system"
	// ScopeUser is a systemd user unit (DEP-036) or a launchd LaunchAgent
	// (DEP-034, OPN-023). It runs while the user is logged in.
	ScopeUser Scope = "user"
)

// Platform describes the host. CurrentPlatform reads it from the process.
type Platform struct {
	OS            string // runtime.GOOS
	Home          string
	XDGDataHome   string
	XDGRuntimeDir string
	ProgramData   string
}

// Options are the `bonnyread service install` flags (DEP-032).
type Options struct {
	Scope        Scope    // empty: the platform default
	DataDir      string   // --data; empty: the platform default
	Account      string   // --user; empty: the platform default
	GrantPairing []string // --grant-pairing: OS users allowed to pair over the local endpoint
	Env          []string // --env KEY=VALUE: extra bootstrap configuration
	Executable   string   // the core binary the service runs
}

// Plan is a resolved service definition.
type Plan struct {
	Scope   Scope
	DataDir string
	Account string
	Config  *kservice.Config
}

// Keys the plan sets itself; --env must not override them.
var managedKeys = []string{"BONNYREAD_DATA_DIR", "BONNYREAD_STATE_DIR", "LOCAL_ENDPOINT", "LOCAL_PAIRING_PRINCIPALS"}

// windowsLocalEndpoint mirrors localpeer.Supported on Windows, which keeps
// the named-pipe endpoint gated until its transport and client
// authentication are verified (#117). Set it to true together with that gate.
var windowsLocalEndpoint = false

var envKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// DefaultScope is LaunchAgent on macOS (OPN-023) and a system service elsewhere.
func DefaultScope(p Platform) Scope {
	if p.OS == "darwin" {
		return ScopeUser
	}
	return ScopeSystem
}

// NewPlan resolves options into a service definition for platform p.
func NewPlan(p Platform, o Options) (Plan, error) {
	scope := o.Scope
	if scope == "" {
		scope = DefaultScope(p)
	}
	if scope != ScopeSystem && scope != ScopeUser {
		return Plan{}, fmt.Errorf("unknown service scope %q (want system or user)", scope)
	}
	if !slices.Contains([]string{"windows", "linux", "darwin"}, p.OS) {
		return Plan{}, fmt.Errorf("service installation is not supported on %s", p.OS)
	}
	if p.OS == "windows" && scope == ScopeUser {
		return Plan{}, errors.New("Windows supports only a system service")
	}
	if scope == ScopeUser && o.Account != "" {
		return Plan{}, errors.New("--user applies only to a system service; a user service runs as the current user")
	}
	if o.Executable == "" {
		return Plan{}, errors.New("the service executable is unknown")
	}

	data := o.DataDir
	if data == "" {
		var err error
		if data, err = defaultDataDir(p, scope); err != nil {
			return Plan{}, err
		}
	}
	if !isAbs(p, data) || strings.ContainsAny(data, "\r\n{}") {
		return Plan{}, fmt.Errorf("--data must be an absolute path, not %q", data)
	}
	account := o.Account
	if account == "" && scope == ScopeSystem {
		account = defaultAccount(p)
	}
	if strings.ContainsAny(account, "\r\n\"") {
		return Plan{}, errors.New("--user contains an unsupported character")
	}

	env := map[string]string{
		"BONNYREAD_DATA_DIR":  data,
		"BONNYREAD_STATE_DIR": join(p, data, "state"),
	}
	// The local endpoint needs the bonnyread group on Unix, which the
	// packages create for system services (DEP-031, DEP-035). User services
	// skip it until the core supports an endpoint without that group.
	switch {
	case p.OS == "windows":
		if windowsLocalEndpoint {
			env["LOCAL_ENDPOINT"] = `\\.\pipe\bonnyread`
		}
	case scope == ScopeSystem:
		env["LOCAL_ENDPOINT"] = "default"
	}
	if len(o.GrantPairing) > 0 {
		if p.OS == "windows" && !windowsLocalEndpoint {
			return Plan{}, errors.New("--grant-pairing is not available on Windows yet: the core keeps the named-pipe endpoint gated until its transport is verified")
		}
		if p.OS == "darwin" {
			return Plan{}, errors.New("--grant-pairing is not supported on macOS; add the user to the bonnyread group instead (DEP-031)")
		}
		if env["LOCAL_ENDPOINT"] == "" {
			return Plan{}, errors.New("--grant-pairing needs the local endpoint, which only a system service has")
		}
		for _, principal := range o.GrantPairing {
			if principal == "" || strings.ContainsAny(principal, ",\r\n") {
				return Plan{}, fmt.Errorf("--grant-pairing %q is not a valid OS user", principal)
			}
		}
		env["LOCAL_PAIRING_PRINCIPALS"] = strings.Join(o.GrantPairing, ",")
	}
	for _, entry := range o.Env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !envKey.MatchString(key) {
			return Plan{}, fmt.Errorf("--env %q must be KEY=VALUE with an upper-case key", entry)
		}
		if slices.Contains(managedKeys, key) {
			return Plan{}, fmt.Errorf("--env cannot set %s; use --data or --grant-pairing", key)
		}
		if _, duplicate := env[key]; duplicate {
			return Plan{}, fmt.Errorf("--env sets %s twice", key)
		}
		env[key] = value
	}
	for key, value := range env {
		if err := checkValue(p, key, value); err != nil {
			return Plan{}, err
		}
	}

	options := kservice.KeyValue{}
	switch p.OS {
	case "windows":
		options["StartType"] = "automatic"
		options["OnFailure"] = "restart"
		options["OnFailureDelayDuration"] = "5s"
	case "linux":
		options["UserService"] = scope == ScopeUser
		options["SystemdScript"] = systemdUnit(scope, data)
	case "darwin":
		options["UserService"] = scope == ScopeUser
		options["KeepAlive"] = true
		options["RunAtLoad"] = true
		if scope == ScopeUser && p.Home != "" {
			// Instead of the home directory itself.
			options["LogDirectory"] = path.Join(p.Home, "Library/Logs")
		}
	}

	config := &kservice.Config{
		Name:        Name,
		DisplayName: "Bonnyread",
		Description: "Bonnyread media automation core",
		Arguments:   []string{"service", "run"},
		Executable:  o.Executable,
		UserName:    account,
		EnvVars:     env,
		Option:      options,
	}
	return Plan{Scope: scope, DataDir: data, Account: account, Config: config}, nil
}

// ControlConfig is the definition for start, stop, status and uninstall,
// which need only the name and scope.
func ControlConfig(p Platform, scope Scope) (*kservice.Config, error) {
	if scope == "" {
		scope = DefaultScope(p)
	}
	if scope != ScopeSystem && scope != ScopeUser {
		return nil, fmt.Errorf("unknown service scope %q (want system or user)", scope)
	}
	if p.OS == "windows" && scope == ScopeUser {
		return nil, errors.New("Windows supports only a system service")
	}
	return &kservice.Config{
		Name:   Name,
		Option: kservice.KeyValue{"UserService": scope == ScopeUser},
	}, nil
}

func defaultDataDir(p Platform, scope Scope) (string, error) {
	switch {
	case p.OS == "windows":
		if p.ProgramData == "" {
			return "", errors.New("%ProgramData% is not set; pass --data")
		}
		return p.ProgramData + `\bonnyread`, nil
	case p.OS == "darwin" && scope == ScopeSystem:
		return "/Library/Application Support/bonnyread", nil
	case p.OS == "darwin":
		if p.Home == "" {
			return "", errors.New("the home directory is unknown; pass --data")
		}
		return path.Join(p.Home, "Library/Application Support/bonnyread"), nil
	case scope == ScopeSystem:
		return "/var/lib/bonnyread", nil
	case p.XDGDataHome != "":
		return path.Join(p.XDGDataHome, "bonnyread"), nil
	case p.Home != "":
		return path.Join(p.Home, ".local/share/bonnyread"), nil
	}
	return "", errors.New("the home directory is unknown; pass --data")
}

func defaultAccount(p Platform) string {
	switch p.OS {
	case "windows":
		// A virtual service account, never LocalSystem (DEP-033).
		return `NT SERVICE\` + Name
	case "darwin":
		return "_bonnyread"
	}
	return "bonnyread"
}

func isAbs(p Platform, dir string) bool {
	if p.OS == "windows" {
		return len(dir) >= 3 && dir[1] == ':' && (dir[2] == '\\' || dir[2] == '/') || strings.HasPrefix(dir, `\\`)
	}
	return path.IsAbs(dir)
}

func join(p Platform, elem ...string) string {
	if p.OS == "windows" {
		return strings.Join(elem, `\`)
	}
	return path.Join(elem...)
}

// checkValue rejects values the service manager would split or expand: the
// systemd unit writes Environment=KEY=VALUE unquoted, and % is a specifier.
func checkValue(p Platform, key, value string) error {
	if strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("%s contains a line break", key)
	}
	if p.OS == "linux" && strings.ContainsAny(value, " \t\"'\\%") {
		return fmt.Errorf("%s contains whitespace, a quote, a backslash or %% that systemd would reinterpret", key)
	}
	return nil
}

// systemdUnit is the unit template (kardianos' template syntax). The system
// unit carries the hardening of DEP-037 and makes the data directory
// writable even under /home.
func systemdUnit(scope Scope, data string) string {
	var unit strings.Builder
	unit.WriteString(`[Unit]
Description={{Description}}
ConditionFileIsExecutable={{Path | cmdEscape}}
After=network-online.target
Wants=network-online.target

[Service]
ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}
{{if UserName}}User={{UserName}}
{{end}}Restart=on-failure
RestartSec=5
TimeoutStopSec=30
UMask=0027
`)
	if scope == ScopeSystem {
		unit.WriteString("NoNewPrivileges=yes\nProtectSystem=full\nProtectHome=read-only\nPrivateTmp=yes\n")
		unit.WriteString("ReadWritePaths=" + filepath.ToSlash(data) + "\n")
	}
	unit.WriteString("{{range EnvVars}}{{.}}\n{{end}}\n[Install]\n")
	if scope == ScopeSystem {
		unit.WriteString("WantedBy=multi-user.target\n")
	} else {
		unit.WriteString("WantedBy=default.target\n")
	}
	return unit.String()
}
