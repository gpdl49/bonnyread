package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/service"
)

const serviceUsage = `usage: bonnyread service install [--scope system|user] [--data DIR] [--user ACCOUNT] [--grant-pairing USER|current-user]... [--env KEY=VALUE]...
       bonnyread service uninstall|start|stop|status [--scope system|user]`

type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(value string) error {
	*l = append(*l, value)
	return nil
}

// runServiceCommand implements `bonnyread service` (DEP-032).
func runServiceCommand(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(serviceUsage)
	}
	action, args := args[0], args[1:]
	if action == "run" {
		if len(args) != 0 {
			return errors.New("usage: bonnyread service run")
		}
		return runAsService()
	}
	flags := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	scope := flags.String("scope", "", "system or user (default: user on macOS, system elsewhere)")
	var options service.Options
	var grants, env listFlag
	if action == "install" {
		flags.StringVar(&options.DataDir, "data", "", "data directory")
		flags.StringVar(&options.Account, "user", "", "account a system service runs as")
		flags.Var(&grants, "grant-pairing", "OS user allowed to pair over the local endpoint (repeatable)")
		flags.Var(&env, "env", "extra bootstrap configuration KEY=VALUE (repeatable)")
	}
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New(serviceUsage)
	}
	platform := service.CurrentPlatform()
	switch action {
	case "install":
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		if executable, err = filepath.EvalSymlinks(executable); err != nil {
			return err
		}
		options.Executable = executable
		options.Scope = service.Scope(*scope)
		for _, grant := range grants {
			for _, principal := range strings.Split(grant, ",") {
				if principal == "current-user" {
					// The installing user's SID (DEP-031, 11-api F1).
					if principal, err = service.CurrentUserPrincipal(); err != nil {
						return err
					}
					if principal == "" {
						fmt.Fprintln(stdout, "Running as SYSTEM: no user to grant local pairing; set up the Owner with `bonnyread setup-url`")
						continue
					}
				}
				options.GrantPairing = append(options.GrantPairing, principal)
			}
		}
		options.Env = env
		plan, err := service.NewPlan(platform, options)
		if err != nil {
			return err
		}
		if err := service.Install(plan); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Installed the %s service %q (data %s)\n", plan.Scope, service.Name, plan.DataDir)
		return nil
	case "uninstall", "start", "stop", "status":
		config, err := service.ControlConfig(platform, service.Scope(*scope))
		if err != nil {
			return err
		}
		if action == "status" {
			status, err := service.Status(config)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, status)
			return nil
		}
		if err := service.Control(config, action); err != nil {
			return err
		}
		if action == "uninstall" && lan.FirewallSupported {
			// DEP-003: the uninstaller is elevated, so it also removes the
			// LAN access rule the desktop app may have added.
			if err := lan.RemoveFirewallRule(); err != nil {
				fmt.Fprintln(stdout, "Could not remove the firewall rule:", err)
			}
		}
		return nil
	}
	return errors.New(serviceUsage)
}

// runAsService is the command line the service manager starts. On Windows,
// where the service has no console, logs also go to <data>/logs.
func runAsService() error {
	if runtime.GOOS == "windows" {
		if data := plainBootstrap("BONNYREAD_DATA_DIR"); data != defaultDataDir {
			logs := filepath.Join(data, "logs")
			if err := os.MkdirAll(logs, 0o750); err == nil {
				if file, err := os.OpenFile(filepath.Join(logs, "bonnyread.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640); err == nil {
					defer file.Close()
					// Only the file: a service has no valid stdout or stderr,
					// and io.MultiWriter stops at the first failing writer.
					// Whatever the core prints, such as the setup URL, goes
					// to the log file too.
					os.Stdout, os.Stderr = file, file
				}
			}
		}
	}
	closeLogging, err := configureLogging([]string{"service", "run"})
	if err != nil {
		return err
	}
	defer closeLogging()

	// The service host waits 25 seconds for Stop, including resource close.
	return service.Run(func(ctx context.Context) error {
		return runWithShutdownGrace(ctx, nil, 20*time.Second)
	}, func(err error) {
		slog.Error("Bonnyread stopped", "error", err)
		os.Exit(1)
	})
}
