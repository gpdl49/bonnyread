package service

import (
	"strings"
	"testing"
)

var (
	linux       = Platform{OS: "linux", Home: "/home/ada", XDGDataHome: "", XDGRuntimeDir: "/run/user/1000"}
	darwin      = Platform{OS: "darwin", Home: "/Users/ada"}
	winPlatform = Platform{OS: "windows", ProgramData: `C:\ProgramData`}
)

func TestNewPlanDefaults(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform Platform
		scope    Scope
		data     string
		account  string
		endpoint string
		user     bool
	}{
		{"linux system", linux, "", "/var/lib/bonnyread", "bonnyread", "default", false},
		{"linux user", linux, ScopeUser, "/home/ada/.local/share/bonnyread", "", "", true},
		{"linux user xdg", Platform{OS: "linux", Home: "/home/ada", XDGDataHome: "/data/ada"}, ScopeUser, "/data/ada/bonnyread", "", "", true},
		{"macOS agent (OPN-023)", darwin, "", "/Users/ada/Library/Application Support/bonnyread", "", "", true},
		{"macOS daemon", darwin, ScopeSystem, "/Library/Application Support/bonnyread", "_bonnyread", "default", false},
		{"windows", winPlatform, "", `C:\ProgramData\bonnyread`, `NT SERVICE\bonnyread`, `\\.\pipe\bonnyread`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := NewPlan(tc.platform, Options{Scope: tc.scope, Executable: "/opt/bonnyread/bonnyread"})
			if err != nil {
				t.Fatal(err)
			}
			if plan.DataDir != tc.data || plan.Account != tc.account || plan.Config.UserName != tc.account {
				t.Fatalf("data %q account %q (config %q); want %q, %q", plan.DataDir, plan.Account, plan.Config.UserName, tc.data, tc.account)
			}
			env := plan.Config.EnvVars
			if env["BONNYREAD_DATA_DIR"] != tc.data || env["BONNYREAD_LOCAL_ENDPOINT"] != tc.endpoint {
				t.Fatalf("env %v", env)
			}
			if state := env["BONNYREAD_STATE_DIR"]; !strings.HasPrefix(state, tc.data) || !strings.HasSuffix(state, "state") {
				t.Fatalf("state directory %q", state)
			}
			if plan.Config.Name != "bonnyread" || strings.Join(plan.Config.Arguments, " ") != "service run" || plan.Config.Executable != "/opt/bonnyread/bonnyread" {
				t.Fatalf("config %+v", plan.Config)
			}
			if tc.platform.OS != "windows" {
				if got, _ := plan.Config.Option["UserService"].(bool); got != tc.user {
					t.Fatalf("UserService = %v", got)
				}
			}
		})
	}
}

func TestLaunchAgentLogs(t *testing.T) {
	plan, err := NewPlan(darwin, Options{Executable: "/Applications/Bonnyread.app/Contents/MacOS/bonnyread"})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Config.Option["LogDirectory"]; got != "/Users/ada/Library/Logs" || plan.Config.Option["KeepAlive"] != true {
		t.Fatalf("options %v", plan.Config.Option)
	}
}

// launchd opens a daemon's log files as its UserName, so they must live
// where the service account can write.
func TestLaunchDaemonLogs(t *testing.T) {
	plan, err := NewPlan(darwin, Options{Scope: ScopeSystem, Executable: "/Applications/Bonnyread.app/Contents/MacOS/bonnyread"})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Config.Option["LogDirectory"]; got != "/Library/Application Support/bonnyread/logs" {
		t.Fatalf("LogDirectory %v", got)
	}
}

func TestSystemdUnitHardening(t *testing.T) {
	plan, err := NewPlan(linux, Options{DataDir: "/home/media/bonnyread", Executable: "/usr/bin/bonnyread"})
	if err != nil {
		t.Fatal(err)
	}
	unit := plan.Config.Option["SystemdScript"].(string)
	for _, line := range []string{
		"NoNewPrivileges=yes", "ProtectSystem=full", "ProtectHome=read-only", "PrivateTmp=yes", "Restart=on-failure",
		"ReadWritePaths=/home/media/bonnyread", "WantedBy=multi-user.target", "{{if UserName}}User={{UserName}}",
		"{{range EnvVars}}{{.}}",
	} {
		if !strings.Contains(unit, line) {
			t.Errorf("system unit lacks %q:\n%s", line, unit)
		}
	}
	plan, err = NewPlan(linux, Options{Scope: ScopeUser, Executable: "/usr/bin/bonnyread"})
	if err != nil {
		t.Fatal(err)
	}
	unit = plan.Config.Option["SystemdScript"].(string)
	if !strings.Contains(unit, "WantedBy=default.target") || strings.Contains(unit, "ProtectSystem") {
		t.Errorf("user unit:\n%s", unit)
	}
}

func TestNewPlanOptions(t *testing.T) {
	plan, err := NewPlan(linux, Options{
		Account: "media", GrantPairing: []string{"ada", "grace"}, Executable: "/usr/bin/bonnyread",
		Env: []string{"BONNYREAD_HTTP_ADDR=0.0.0.0:7979", "BONNYREAD_INDEXER_KEY_FILE=/etc/bonnyread/indexer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := plan.Config.EnvVars
	if plan.Account != "media" || env["BONNYREAD_LOCAL_PAIRING_PRINCIPALS"] != "ada,grace" || env["BONNYREAD_HTTP_ADDR"] != "0.0.0.0:7979" ||
		env["BONNYREAD_INDEXER_KEY_FILE"] != "/etc/bonnyread/indexer" {
		t.Fatalf("plan %+v env %v", plan, env)
	}
	if plan, err = NewPlan(winPlatform, Options{DataDir: `D:\Bonnyread`, Executable: `C:\Program Files\Bonnyread\bonnyread.exe`}); err != nil {
		t.Fatal(err)
	} else if plan.Config.EnvVars["BONNYREAD_STATE_DIR"] != `D:\Bonnyread\state` || plan.Config.Option["OnFailure"] != "restart" {
		t.Fatalf("windows plan %+v", plan.Config)
	}
}

func TestNewPlanRejects(t *testing.T) {
	exe := "/usr/bin/bonnyread"
	for name, tc := range map[string]struct {
		platform Platform
		options  Options
		want     string
	}{
		"windows user scope":    {winPlatform, Options{Scope: ScopeUser, Executable: exe}, "only a system service"},
		"unknown scope":         {linux, Options{Scope: "session", Executable: exe}, "unknown service scope"},
		"unsupported OS":        {Platform{OS: "plan9"}, Options{Executable: exe}, "not supported"},
		"account in user scope": {darwin, Options{Account: "ada", Executable: exe}, "--user applies only"},
		"relative data":         {linux, Options{DataDir: "data", Executable: exe}, "absolute path"},
		"windows relative data": {winPlatform, Options{DataDir: `bonnyread`, Executable: exe}, "absolute path"},
		"template in data":      {linux, Options{DataDir: "/srv/{{Path}}", Executable: exe}, "absolute path"},
		"space in linux data":   {linux, Options{DataDir: "/srv/my media", Executable: exe}, "systemd would reinterpret"},
		"bad env":               {linux, Options{Env: []string{"lower=1"}, Executable: exe}, "upper-case key"},
		"env without value":     {linux, Options{Env: []string{"KEY"}, Executable: exe}, "KEY=VALUE"},
		"managed env":           {linux, Options{Env: []string{"BONNYREAD_STATE_DIR=/x"}, Executable: exe}, "cannot set"},
		"duplicate env":         {linux, Options{Env: []string{"A=1", "A=2"}, Executable: exe}, "twice"},
		"line break in env":     {darwin, Options{Env: []string{"A=1\n2"}, Executable: exe}, "line break"},
		"grant in user scope":   {linux, Options{Scope: ScopeUser, GrantPairing: []string{"ada"}, Executable: exe}, "only a system service"},
		"grant on macOS":        {darwin, Options{Scope: ScopeSystem, GrantPairing: []string{"ada"}, Executable: exe}, "bonnyread group"},
		"grant with comma":      {linux, Options{GrantPairing: []string{"a,b"}, Executable: exe}, "not a valid OS user"},
		"missing executable":    {linux, Options{}, "executable"},
		"no ProgramData":        {Platform{OS: "windows"}, Options{Executable: exe}, "ProgramData"},
		"quote in account":      {linux, Options{Account: `a"b`, Executable: exe}, "unsupported character"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewPlan(tc.platform, tc.options)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestControlConfig(t *testing.T) {
	config, err := ControlConfig(darwin, "")
	if err != nil || config.Name != "bonnyread" || config.Option["UserService"] != true {
		t.Fatalf("darwin default: %+v, %v", config, err)
	}
	config, err = ControlConfig(linux, "")
	if err != nil || config.Option["UserService"] != false {
		t.Fatalf("linux default: %+v, %v", config, err)
	}
	if _, err := ControlConfig(winPlatform, ScopeUser); err == nil {
		t.Fatal("windows user scope accepted")
	}
	if _, err := ControlConfig(linux, "other"); err == nil {
		t.Fatal("unknown scope accepted")
	}
}

func TestWindowsGrantPairing(t *testing.T) {
	plan, err := NewPlan(winPlatform, Options{GrantPairing: []string{"S-1-5-21-1-2-3-1001"}, Executable: `C:\Program Files\bonnyread\bonnyread.exe`})
	if err != nil {
		t.Fatal(err)
	}
	env := plan.Config.EnvVars
	if env["BONNYREAD_LOCAL_ENDPOINT"] != WindowsLocalEndpoint || env["BONNYREAD_LOCAL_PAIRING_PRINCIPALS"] != "S-1-5-21-1-2-3-1001" {
		t.Fatalf("env %v", env)
	}
}
