package api

import (
	"encoding/json"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestChangeAudienceRules(t *testing.T) {
	for _, tc := range []struct {
		kind, data, permission, mediaKind string
	}{
		{"resource.changed", `{"resource":"download"}`, "activity:read", "movie"},
		{"resource.changed", `{"resource":"tv_download"}`, "activity:read", "tv"},
		{"resource.changed", `{"resource":"item"}`, "library:read", "movie"},
		{store.DownloadProgressKind, `{"resource":"download"}`, "activity:read", "movie"},
		{"library.scan_completed", `{}`, "library:read", "movie"},
		{"resource.changed", `{"resource":"other"}`, "", ""},
		{"job", `{}`, "", ""},
	} {
		got := ChangeAudience(func(kind string) bool { return kind == "library.scan_completed" }, tc.kind, json.RawMessage(tc.data))
		if tc.permission == "" {
			if got != nil {
				t.Fatalf("%s %s audience = %+v", tc.kind, tc.data, got)
			}
			continue
		}
		if got == nil || got.Permission != tc.permission || got.Kind != tc.mediaKind {
			t.Fatalf("%s %s audience = %+v", tc.kind, tc.data, got)
		}
	}
}
