package notify

import (
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
)

type openAPISchema struct {
	Enum       []string                 `yaml:"enum"`
	Properties map[string]openAPISchema `yaml:"properties"`
	Ref        string                   `yaml:"$ref"`
}

// TestEventCatalogMatchesOpenAPI checks the webhook contract (PLT-074): every
// catalog type is in the published enum, its payload schema exists, and the
// template context declares no field the payload schema lacks (PLT-154).
func TestEventCatalogMatchesOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi/first-live.yaml")
	requireOK(t, err)
	var document struct {
		Components struct {
			Schemas map[string]openAPISchema `yaml:"schemas"`
		} `yaml:"components"`
	}
	requireOK(t, yaml.Unmarshal(raw, &document))
	schemas := document.Components.Schemas
	ids := schemas["NotificationEventType"].Properties["id"].Enum
	for _, kind := range contract.Types {
		if !slices.Contains(ids, kind.ID) {
			t.Errorf("%s is not in NotificationEventType.id", kind.ID)
		}
		schema, ok := schemas[kind.DataSchema]
		if !ok {
			t.Errorf("%s: data schema %s is not in the OpenAPI document", kind.ID, kind.DataSchema)
			continue
		}
		declared, ok := dataSchemas[kind.ID]
		if !ok {
			t.Errorf("%s has no template data schema", kind.ID)
			continue
		}
		for _, field := range declared.fields {
			property, ok := schema.Properties[field.name]
			if !ok {
				t.Errorf("%s: template field data.%s is not in %s", kind.ID, field.name, kind.DataSchema)
				continue
			}
			if property.Ref != "" {
				property = schemas[property.Ref[len("#/components/schemas/"):]]
			}
			for _, child := range field.node.fields {
				if _, ok := property.Properties[child.name]; !ok {
					t.Errorf("%s: template field data.%s.%s is not in %s", kind.ID, field.name, child.name, kind.DataSchema)
				}
			}
		}
	}
	for _, id := range ids {
		if _, ok := contract.Lookup(id); !ok {
			t.Errorf("published event type %s is not in the catalog", id)
		}
	}
}

// TestEventCatalogHasPLT074Types lists the types PLT-074 requires by name.
func TestEventCatalogHasPLT074Types(t *testing.T) {
	required := []string{
		"download.grabbed", "file.imported", "file.upgraded", "file.deleted", "subtitle.downloaded",
		"profile.update_blocked", "profile.publish_failed", "profile.conflict_pending",
		"irc.disconnected", "download.extraction_failed", "download.manual_interaction_required",
		"health.failed", "health.restored", "job.failed", "plugin.disabled",
	}
	for _, id := range required {
		kind, ok := contract.Lookup(id)
		if !ok {
			t.Errorf("catalog lacks %s", id)
			continue
		}
		if DefaultTemplate(id).Subject == "" {
			t.Errorf("%s has no default template", id)
		}
		if kind.Permission == "" {
			t.Errorf("%s has no audience permission", id)
		}
	}
	for _, prefix := range []string{"request.", "issue."} {
		found := false
		for _, kind := range contract.StagedTypes() {
			found = found || len(kind.ID) > len(prefix) && kind.ID[:len(prefix)] == prefix
		}
		if !found {
			t.Errorf("catalog lacks %s* types", prefix)
		}
	}
	if kind, _ := contract.Lookup(contract.IRCDisconnected); !kind.Admin {
		t.Error("irc.disconnected must be an admin event")
	}
}
