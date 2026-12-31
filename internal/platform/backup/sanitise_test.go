package backup

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestSensitiveEntFieldsHaveSanitisationRules(t *testing.T) {
	// Ent does not carry Sensitive markers into the SQL migration descriptors.
	// Check source annotations so a new sensitive column fails closed in review.
	packages, err := parser.ParseDir(token.NewFileSet(), "../store/schema", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]string{
		"Download":    "downloads",
		"EgressProxy": "egress_proxies", "SolverClearance": "solver_clearances", "TorrentClient": "torrent_clients",
		"APIKey": "api_keys", "Credential": "credentials", "Indexer": "indexers", "NotificationTarget": "notification_targets", "Server": "servers",
		"TotpRecoveryCode": "totp_recovery_codes", "TotpSecret": "totp_secrets", "User": "users",
		"DeviceCredential": "device_credentials", "TVPackDownload": "tv_pack_downloads", "PairingSecret": "pairing_secrets", "IndexerSession": "indexer_sessions",
		"OIDCProvider": "oidc_providers", "IdentitySettings": "identity_settings", "PcdDatabase": "pcd_databases", "IrcNetwork": "irc_networks", "IrcChannel": "irc_channels",
	}
	found := 0
	for _, file := range packages["schema"].Files {
		for _, declaration := range file.Decls {
			method, ok := declaration.(*ast.FuncDecl)
			if !ok || method.Recv == nil || method.Name.Name != "Fields" {
				continue
			}
			receiver, ok := method.Recv.List[0].Type.(*ast.Ident)
			if !ok {
				if pointer, pointerOK := method.Recv.List[0].Type.(*ast.StarExpr); pointerOK {
					receiver, ok = pointer.X.(*ast.Ident)
				}
			}
			if !ok {
				t.Fatal("unsupported ent schema receiver")
			}
			ast.Inspect(method.Body, func(node ast.Node) bool {
				marker, ok := node.(*ast.SelectorExpr)
				if !ok || marker.Sel.Name != "Sensitive" {
					return true
				}
				found++
				field := fieldName(marker.X)
				table := tables[receiver.Name]
				_, replaced := sanitisedColumns[table][field]
				if field == "" || table == "" || (!replaced && !omitSanitisedTable(table)) {
					t.Errorf("sensitive field %s.%s has no sanitisation rule", receiver.Name, field)
				}
				return false
			})
		}
	}
	if found == 0 {
		t.Fatal("no ent Sensitive annotations checked")
	}
}

func fieldName(node ast.Expr) string {
	for {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return ""
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "field" && len(call.Args) > 0 {
			if literal, ok := call.Args[0].(*ast.BasicLit); ok {
				name, _ := strconv.Unquote(literal.Value)
				return name
			}
			return ""
		}
		node = selector.X
	}
}
