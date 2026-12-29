//go:build windows

package lan

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const firewallSupported = true

// netsh parses its own command line, so it is built here with the quoting
// netsh expects (name="…" program="…") instead of Go's argument escaping.
func netsh(args string) (string, error) {
	system := os.Getenv("SystemRoot")
	if system == "" {
		system = `C:\Windows`
	}
	exe := filepath.Join(system, "System32", "netsh.exe")
	cmd := exec.Command(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + exe + `" ` + args, HideWindow: true}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func quoted(value string) (string, error) {
	if strings.ContainsAny(value, "\"\r\n") {
		return "", errors.New("value contains a quote or newline")
	}
	return `"` + value + `"`, nil
}

// AddFirewallRule allows inbound TCP on port and UDP 5353 to program. It
// replaces existing rules of the same name, so it can be repeated. It needs
// an elevated caller: the desktop app runs `bonnyread firewall add` with UAC.
func AddFirewallRule(program string, port int) error {
	if port < 1 || port > 65535 {
		return errors.New("port must be 1 to 65535")
	}
	prog, err := quoted(program)
	if err != nil {
		return err
	}
	if err := RemoveFirewallRule(); err != nil {
		return err
	}
	name, _ := quoted(FirewallRuleName)
	for _, rule := range []string{"protocol=TCP localport=" + strconv.Itoa(port), "protocol=UDP localport=5353"} {
		out, err := netsh("advfirewall firewall add rule name=" + name + " dir=in action=allow enable=yes profile=private,domain " +
			rule + " program=" + prog)
		if err != nil {
			return fmt.Errorf("netsh add rule: %w: %s", err, strings.TrimSpace(out))
		}
	}
	return nil
}

// RemoveFirewallRule deletes the rules; none present is not an error.
func RemoveFirewallRule() error {
	present, err := FirewallRulePresent()
	if err != nil || !present {
		return err
	}
	name, _ := quoted(FirewallRuleName)
	out, err := netsh("advfirewall firewall delete rule name=" + name)
	if err != nil {
		return fmt.Errorf("netsh delete rule: %w: %s", err, strings.TrimSpace(out))
	}
	return nil
}

// FirewallRulePresent reports whether a rule of that name exists. Reading
// rules needs no elevation.
func FirewallRulePresent() (bool, error) {
	name, _ := quoted(FirewallRuleName)
	out, err := netsh("advfirewall firewall show rule name=" + name)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil // "No rules match the specified criteria."
	}
	return false, fmt.Errorf("netsh show rule: %w: %s", err, strings.TrimSpace(out))
}
