package lan

// FirewallRuleName names the Windows inbound rules for LAN access: one for
// TCP on the listener port and one for mDNS (UDP 5353), both limited to the
// core executable and to private and domain networks.
const FirewallRuleName = "Bonnyread LAN access"

// FirewallSupported reports whether this OS needs the firewall helper. Only
// Windows blocks inbound connections to a service by default (DEP-003);
// macOS and Linux firewalls are left to the user.
const FirewallSupported = firewallSupported
