package backup

// Sensitive ent fields are either replaced here or removed with their
// credential table. Also classify legacy credential-bearing URLs and opaque
// payloads that may contain upstream credentials or echo request data.
// Omit transient holds because they can contain private release URLs, and
// plug-in key-value state because it holds tracker cookies and tokens.
var sanitisedColumns = map[string]map[string]any{
	"audit_events":         {"diff": nil},
	"egress_proxies":       {"username": "", "password": ""},
	"downloads":            {"nzb_url": "", "detail": "credentials_removed"},
	"entities":             {"attrs": nil},
	"events":               {"data": "{}"},
	"health_issues":        {"args": nil},
	"identity_settings":    {"oidc_state_key": nil},
	"indexers":             {"api_key": "", "base_url": "", "enable_interactive_search": false, "enable_rss": false, "enable_auto_search": false, "search_parameters": "{}", "settings": nil, "irc_settings": nil},
	"irc_networks":         {"pass": "", "auth_password": "", "invite_command": "", "enabled": false},
	"irc_channels":         {"key": ""},
	"indexer_states":       {"caps": nil, "facets": nil},
	"oidc_providers":       {"client_secret": ""},
	"pcd_databases":        {"access_token": nil},
	"notification_targets": {"urls": "[]", "signing_secret": "", "script_args": "[]", "smtp_username": "", "smtp_password": "", "access_token": "", "recipient": "", "last_error": "", "enabled": false},
	"searches":             {"releases": nil},
	"torrent_clients":      {"username": "", "secret": ""},
	"servers":              {"owner_hash": []byte{}, "owner_salt": []byte{}},
	"tv_pack_grabs":        {"nzb_url": "", "offer_snapshot": nil, "client_id": "", "held_client_id": "", "detail": "credentials_removed"},
	"users":                {"password_hash": nil},
}

func omitSanitisedTable(name string) bool {
	switch name {
	case "api_keys", "device_credentials", "local_os_identities", "credentials", "indexer_discovered_releases", "indexer_searches", "notification_deliveries",
		"login_challenges", "login_throttles", "operations", "pairing_secrets", "pending_grabs", "sessions",
		"totp_recovery_codes", "totp_secrets", "solver_clearances", "plugin_kvs", "indexer_sessions":
		return true
	default:
		return false
	}
}

func sanitiseValue(table, column string, value any) any {
	if replacement, ok := sanitisedColumns[table][column]; ok {
		return replacement
	}
	return value
}
