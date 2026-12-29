package notify

import (
	"flag"
	"os"
	"strings"
	"testing"
)

var updateTemplateDocs = flag.Bool("update-template-docs", false, "rewrite TEMPLATES.md")

// templateDocs renders the per-event variable reference from the same
// schema that validation and rendering use.
func templateDocs() string {
	var out strings.Builder
	out.WriteString("# Notification template variables\n\n")
	out.WriteString("Generated from `templates.go` by `go test ./internal/platform/notify -run TestTemplateDocs -update-template-docs`. ")
	out.WriteString("Templates are logic-less Mustache (D26, `docs/spec/12-platform.md` PLT-154). ")
	out.WriteString("Use a list inside a section, for example `{{#data.targets}}{{itemId}}{{/data.targets}}`; ")
	out.WriteString("`name[].field` marks a field of each list item. HTML bodies receive HTML-escaped values. ")
	out.WriteString("Fields that backup sanitisation strips, such as a download `reason`, are not available.\n")
	for _, kind := range TemplateEventTypes() {
		out.WriteString("\n## `" + kind.ID + "`\n\n" + kind.Description + "\n\n| Variable | Type | Description |\n|---|---|---|\n")
		for _, variable := range Variables(kind.ID) {
			out.WriteString("| `" + variable.Name + "` | " + variable.Type + " | " + variable.Description + " |\n")
		}
		template := DefaultTemplate(kind.ID)
		out.WriteString("\nDefault subject: `" + template.Subject + "`\n")
	}
	return out.String()
}

func TestTemplateDocsAreCurrent(t *testing.T) {
	want := templateDocs()
	if *updateTemplateDocs {
		requireOK(t, os.WriteFile("TEMPLATES.md", []byte(want), 0o644))
	}
	got, err := os.ReadFile("TEMPLATES.md")
	requireOK(t, err)
	if string(got) != want {
		t.Fatal("TEMPLATES.md is stale; run go test ./internal/platform/notify -run TestTemplateDocs -update-template-docs")
	}
}
