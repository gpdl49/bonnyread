//go:build !windows

package lan

const firewallSupported = false

// AddFirewallRule is a no-op outside Windows.
func AddFirewallRule(string, int) error { return nil }

// RemoveFirewallRule is a no-op outside Windows.
func RemoveFirewallRule() error { return nil }

// FirewallRulePresent is always false outside Windows.
func FirewallRulePresent() (bool, error) { return false, nil }
