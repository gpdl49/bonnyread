package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	kservice "github.com/kardianos/service"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

// CurrentPlatform describes the running host.
func CurrentPlatform() Platform {
	home, _ := os.UserHomeDir()
	return Platform{
		OS:            runtime.GOOS,
		Home:          home,
		XDGDataHome:   os.Getenv("XDG_DATA_HOME"),
		XDGRuntimeDir: os.Getenv("XDG_RUNTIME_DIR"),
		ProgramData:   os.Getenv("ProgramData"),
	}
}

// Install creates the data directory, hands it to the service account and
// registers the service. It does not start it.
func Install(plan Plan) error {
	if err := os.MkdirAll(plan.DataDir, 0o750); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	// A log directory inside the data directory is granted with it.
	if logs, ok := plan.Config.Option["LogDirectory"].(string); ok && plan.Scope == ScopeSystem {
		if err := os.MkdirAll(logs, 0o750); err != nil {
			return fmt.Errorf("create log directory: %w", err)
		}
	}
	if plan.Scope == ScopeSystem {
		if err := grantDataDir(plan.DataDir, plan.Account); err != nil {
			return fmt.Errorf("grant %s access to %s: %w", plan.Account, plan.DataDir, err)
		}
	}
	svc, err := kservice.New(noop{}, plan.Config)
	if err != nil {
		return err
	}
	if err := svc.Install(); err != nil {
		return fmt.Errorf("install service: %w", err)
	}
	// Windows creates the virtual account with the service, so its ACL is
	// granted only now.
	if plan.Scope == ScopeSystem {
		if err := grantAfterInstall(plan.DataDir, plan.Account); err != nil {
			_ = svc.Uninstall()
			return fmt.Errorf("grant %s access to %s: %w", plan.Account, plan.DataDir, err)
		}
	}
	return nil
}

// Control runs start, stop or uninstall. Uninstalling stops the service
// first and keeps the data directory (DEP-030).
func Control(config *kservice.Config, action string) error {
	svc, err := kservice.New(noop{}, config)
	if err != nil {
		return err
	}
	switch action {
	case "start":
		return svc.Start()
	case "stop":
		return svc.Stop()
	case "uninstall":
		if status, err := svc.Status(); err == nil && status == kservice.StatusRunning {
			if err := svc.Stop(); err != nil {
				return fmt.Errorf("stop service: %w", err)
			}
		}
		return svc.Uninstall()
	}
	return fmt.Errorf("unknown service action %q", action)
}

// Status reports "running", "stopped" or "not installed".
func Status(config *kservice.Config) (string, error) {
	svc, err := kservice.New(noop{}, config)
	if err != nil {
		return "", err
	}
	status, err := svc.Status()
	switch {
	case errors.Is(err, kservice.ErrNotInstalled):
		return "not installed", nil
	case err != nil:
		return "", err
	case status == kservice.StatusRunning:
		return "running", nil
	case status == kservice.StatusStopped:
		return "stopped", nil
	}
	return "unknown", nil
}

// Run hosts serve under the service manager: it answers SCM control
// requests on Windows and SIGTERM or SIGINT elsewhere, and cancels serve's
// context on stop. If serve fails on its own, exit is called with the error
// so the process ends non-zero and the manager restarts it (systemd
// Restart=on-failure, SCM failure actions, launchd KeepAlive).
func Run(serve func(context.Context) error, exit func(error)) error {
	program := &hosted{serve: serve, exit: exit, done: make(chan error, 1)}
	svc, err := kservice.New(program, &kservice.Config{Name: Name})
	if err != nil {
		return err
	}
	// The Windows event log or syslog, which also sees failures that happen
	// before the core's own logging is set up.
	if logger, err := svc.SystemLogger(nil); err == nil {
		program.logger = logger
	}
	if err := svc.Run(); err != nil {
		program.logError(err)
		return err
	}
	return program.result
}

func (h *hosted) logError(err error) {
	if h.logger != nil {
		_ = h.logger.Error(logging.Scrub("Bonnyread stopped: " + err.Error()))
	}
}

type hosted struct {
	serve  func(context.Context) error
	exit   func(error)
	logger kservice.Logger
	cancel context.CancelFunc
	done   chan error
	result error
}

func (h *hosted) Start(kservice.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		err := h.serve(ctx)
		if ctx.Err() == nil {
			if err == nil {
				err = errors.New("the core stopped unexpectedly")
			}
			h.logError(err)
			h.exit(err)
		}
		h.done <- err
	}()
	return nil
}

func (h *hosted) Stop(kservice.Service) error {
	h.cancel()
	select {
	case err := <-h.done:
		if err != nil && !errors.Is(err, context.Canceled) {
			h.result = err
		}
	case <-time.After(25 * time.Second):
		h.result = errors.New("the core did not stop within 25 s")
	}
	return nil
}

type noop struct{}

func (noop) Start(kservice.Service) error { return nil }
func (noop) Stop(kservice.Service) error  { return nil }
