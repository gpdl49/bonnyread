package bundle

import (
	"strings"
	"testing"
)

func TestManifestRequiresDeclarations(t *testing.T) {
	for _, field := range []string{
		"id", "version", "abi", "kind", "min_host_version", "license", "settings_schema",
		"credentials", "capabilities", "hosts", "memory_mib", "rate", "quotas",
	} {
		t.Run(field, func(t *testing.T) {
			for _, value := range []string{"", "null"} {
				data := manifestWith(t, map[string]string{field: value})
				if _, err := parseManifest([]byte(data)); err == nil {
					t.Fatalf("accepted %s with replacement %q", field, value)
				}
			}
		})
	}
}

func TestManifestRejectsInvalidDeclarations(t *testing.T) {
	tests := []struct{ field, value string }{
		{"id", `"../bad"`},
		{"version", `"v1.2.3"`},
		{"version", `"1.2.3-01"`},
		{"min_host_version", `"latest"`},
		{"abi", "2"},
		{"kind", `"irc"`},
		{"kind", `"subtitle-provider"`},
		{"license", `" "`},
		{"hosts", `["https://api.example.test"]`},
		{"hosts", `["api.example.test:443"]`},
		{"hosts", `["*.127.0.0.1"]`},
		{"hosts", `["*"]`},
		{"hosts", `["api.example.test","api.example.test"]`},
		{"capabilities", `{"shell":true}`},
		{"capabilities", `{"http":{"hosts":["other.example.test"]}}`},
		{"capabilities", `{"http":{"max_response_bytes":20971521}}`},
		{"capabilities", `{"kv":{"quota_kb":0}}`},
		{"capabilities", `{"hi_verifiable":false}`},
		{"memory_mib", "257"},
		{"memory_mib", "-1"},
		{"rate", `{"rps":0.5}`},
		{"rate", `{"rps":0,"burst":5}`},
		{"quotas", `[{"name":"requests","per":"minute","limit":5,"limit_from_setting":"requests"}]`},
		{"quotas", `[{"name":"requests","per":"minute"}]`},
		{"quotas", `[{"name":"requests","per":"minute","limit":0}]`},
		{"quotas", `[{"name":"downloads","per":"day","limit":5,"reset":{"at":"24:00","tz":"UTC"}}]`},
		{"credentials", `[{"name":"api_key","kind":"api_key","value":"synthetic"}]`},
		{"credentials", `[{"name":"api_key","kind":"api_key"},{"name":"api_key","kind":"api_key"}]`},
		{"settings_schema", `[]`},
		{"settings_schema", `{"type":"unknown"}`},
		{"settings_schema", `{"$ref":"file:///synthetic.json"}`},
		{"settings_schema", `{"$ref":"https://example.test/schema.json"}`},
		{"media", `["movie"]`},
		{"languages", `null`},
		{"flags", `{}`},
		{"throttle", `{}`},
		{"unknown_field", "true"},
	}
	for _, tt := range tests {
		t.Run(tt.field+"/"+tt.value, func(t *testing.T) {
			input := manifestWith(t, map[string]string{tt.field: tt.value})
			if _, err := parseManifest([]byte(input)); err == nil {
				t.Fatal("accepted invalid field")
			}
		})
	}
}

func TestManifestJSON(t *testing.T) {
	for name, input := range map[string]string{
		"duplicate field":     strings.Replace(baseManifest, `"abi":1`, `"abi":1,"abi":1`, 1),
		"duplicate in schema": strings.Replace(baseManifest, `"type":"object"`, `"type":"object","type":"object"`, 1),
		"case variant":        strings.Replace(baseManifest, `"abi"`, `"ABI"`, 1),
		"invalid UTF-8":       strings.Replace(baseManifest, `synthetic.test`, "\xff", 1),
		"trailing JSON":       baseManifest + " {}",
		"nesting limit":       strings.Replace(baseManifest, `"default":null`, `"default":`+strings.Repeat("[", 64)+"0"+strings.Repeat("]", 64), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseManifest([]byte(input)); err == nil {
				t.Fatal("accepted invalid manifest JSON")
			}
		})
	}
}

func TestManifestDefaultsAndLocalSchemaRef(t *testing.T) {
	input := manifestWith(t, map[string]string{
		"capabilities":    "{}",
		"memory_mib":      "0",
		"hosts":           "[]",
		"credentials":     "[]",
		"quotas":          "[]",
		"settings_schema": `{"$defs":{"config":{"type":"object"}},"$ref":"#/$defs/config"}`,
	})
	if _, err := parseManifest([]byte(input)); err != nil {
		t.Fatal(err)
	}
}

func TestSubtitleManifest(t *testing.T) {
	changes := map[string]string{
		"kind": `"subtitle_provider"`, "media": `["episode"]`, "languages": `"any"`,
		"throttle": `{}`, "flags": `{"ai_translated_opt_in":false,"machine_translated_opt_in":false}`,
	}
	if _, err := parseManifest([]byte(manifestWith(t, changes))); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct{ field, value string }{
		{"media", ""}, {"media", `["episode","episode"]`}, {"media", `["series"]`},
		{"languages", ""}, {"languages", `[]`}, {"languages", `["eng","ENG"]`}, {"languages", `"eng"`},
		{"throttle", ""}, {"throttle", `{"download_limit":"-4h"}`},
		{"throttle", `{"download_limit":{"reset":{"at":"01:00","tz":"Synthetic/Unknown"}}}`},
		{"flags", ""}, {"flags", `{"ai_translated_opt_in":true}`},
	} {
		t.Run(tt.field+"/"+tt.value, func(t *testing.T) {
			previous := changes[tt.field]
			changes[tt.field] = tt.value
			defer func() { changes[tt.field] = previous }()
			if _, err := parseManifest([]byte(manifestWith(t, changes))); err == nil {
				t.Fatal("accepted invalid subtitle manifest")
			}
		})
	}
}
