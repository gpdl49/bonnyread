package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/lan"
)

// runFirewallCommand is the elevated helper of DEP-003: the desktop app runs
// `bonnyread firewall add|remove` with UAC when LAN access changes, because
// the service account cannot change firewall rules. Outside Windows it
// reports that no rule is needed.
func runFirewallCommand(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: bonnyread firewall add|remove|status [--port N]")
	}
	flags := flag.NewFlagSet("firewall "+args[0], flag.ContinueOnError)
	port := flags.Int("port", 7979, "listener port")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if !lan.FirewallSupported {
		_, err := fmt.Fprintln(out, "not-needed")
		return err
	}
	switch args[0] {
	case "add":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
		if err := lan.AddFirewallRule(exe, *port); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "present")
		return err
	case "remove":
		if err := lan.RemoveFirewallRule(); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "absent")
		return err
	case "status":
		present, err := lan.FirewallRulePresent()
		if err != nil {
			return err
		}
		state := "absent"
		if present {
			state = "present"
		}
		_, err = fmt.Fprintln(out, state)
		return err
	}
	return errors.New("usage: bonnyread firewall add|remove|status [--port N]")
}
