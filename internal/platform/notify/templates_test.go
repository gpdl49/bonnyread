package notify

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
)

func templateCodes(errs []TemplateError) []string {
	codes := make([]string, len(errs))
	for i, err := range errs {
		codes[i] = err.Part + ":" + err.Code
	}
	return codes
}

func TestDefaultTemplatesRenderForEveryEventType(t *testing.T) {
	instance := contract.Instance{Name: "Synthetic", URL: "http://127.0.0.1:7979"}
	types := TemplateEventTypes()
	if len(types) != len(contract.Types)+1 {
		t.Fatalf("template types = %d, want the catalog plus the test event", len(types))
	}
	for _, kind := range types {
		template := DefaultTemplate(kind.ID)
		if errs := ValidateTemplate(template); errs != nil {
			t.Fatalf("default template for %s is invalid: %v", kind.ID, templateCodes(errs))
		}
		if template.HTML == "" {
			t.Errorf("default template for %s has no HTML body", kind.ID)
		}
		rendered, err := Render(template, SyntheticEvent(kind.ID, instance, time.Now()))
		if err != nil {
			t.Fatalf("render %s: %v", kind.ID, err)
		}
		for name, part := range map[string]string{"subject": rendered.Subject, "text": rendered.Text, "html": rendered.HTML} {
			if strings.TrimSpace(part) == "" || strings.Contains(part, "{{") {
				t.Errorf("%s %s rendered as %q", kind.ID, name, part)
			}
		}
		if !strings.Contains(rendered.Text, "Synthetic") || strings.ContainsAny(rendered.Subject, "\r\n") {
			t.Errorf("%s rendered without context: %+v", kind.ID, rendered)
		}
		if len(Variables(kind.ID)) == 0 {
			t.Errorf("%s documents no variables", kind.ID)
		}
	}
	grabbed, err := Render(DefaultTemplate(contract.Grabbed), SyntheticEvent(contract.Grabbed, instance, time.Now()))
	if err != nil || grabbed.Subject != "Grabbed: Synthetic.Movie.2024.1080p.WEB-DL-GROUP" ||
		!strings.Contains(grabbed.Text, "Item 42, slot 1080p") {
		t.Fatalf("grabbed = %+v (%v)", grabbed, err)
	}
	imported, err := Render(DefaultTemplate(contract.FileImported), SyntheticEvent(contract.FileImported, instance, time.Now()))
	if err != nil || !strings.Contains(imported.Text, "Size: 4294967296 bytes") {
		t.Fatalf("file.imported = %+v (%v)", imported, err)
	}
}

func hostileEvent() contract.Envelope {
	data, _ := json.Marshal(map[string]any{
		"downloadId": "d", "releaseTitle": `<script>alert("x")</script> & 'quote'`,
		"targets": []map[string]string{{"itemId": "<b>1</b>", "slot": "1080p"}},
		"reason":  "https://indexer.invalid/api?apikey=synthetic-upstream-key",
		"apiKey":  "synthetic-unlisted-field",
	})
	return contract.NewEnvelope(contract.DownloadFailed, contract.Instance{Name: "Home", URL: "http://127.0.0.1"},
		contract.Source{Subject: contract.Subject{Kind: "movie", ID: "1"}, Data: data}, time.Now())
}

func TestTemplateHTMLBodiesEscapeEveryValue(t *testing.T) {
	template := contract.Template{
		EventType: contract.DownloadFailed,
		Subject:   "Failed {{data.releaseTitle}}\r\nBcc: someone@example.invalid",
		Text:      "{{data.releaseTitle}}",
		HTML: `<p>{{data.releaseTitle}}</p><p>{{{data.releaseTitle}}}</p><p>{{&data.releaseTitle}}</p>` +
			`{{=<% %>=}}<p><%{data.releaseTitle}%></p><%={{ }}=%>{{#data.targets}}<i>{{{itemId}}}</i>{{/data.targets}}`,
	}
	if errs := ValidateTemplate(template); errs != nil {
		t.Fatal(templateCodes(errs))
	}
	rendered, err := Render(template, hostileEvent())
	if err != nil {
		t.Fatal(err)
	}
	escaped := `&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; &amp; &#39;quote&#39;`
	if strings.Contains(rendered.HTML, "<script>") || strings.Contains(rendered.HTML, "<b>") ||
		strings.Count(rendered.HTML, escaped) != 4 || !strings.Contains(rendered.HTML, "<i>&lt;b&gt;1&lt;/b&gt;</i>") {
		t.Fatalf("HTML body was not escaped: %s", rendered.HTML)
	}
	if rendered.Text != `<script>alert("x")</script> & 'quote'` {
		t.Fatalf("plain-text body was escaped: %q", rendered.Text)
	}
	if strings.ContainsAny(rendered.Subject, "\r\n") || !strings.HasPrefix(rendered.Subject, "Failed <script>") {
		t.Fatalf("subject kept a line break: %q", rendered.Subject)
	}
}

func TestTemplateValidationErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		t    contract.Template
		want []string
	}{
		{"valid sections and outer lookups", contract.Template{EventType: contract.Grabbed, Subject: "{{data.releaseTitle}}",
			Text: "{{#data.targets}}{{itemId}} {{slot}} {{instance.name}} {{data.downloadId}}{{/data.targets}}{{^data.actions}}none{{/data.actions}}{{#data.actions}}{{.}}{{/data.actions}}{{#event.test}}test{{/event.test}}{{! comment }}"}, nil},
		{"unclosed section", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: "{{#data.targets}}\n{{itemId}}"},
			[]string{"text:syntax"}},
		{"unmatched tag", contract.Template{EventType: contract.Grabbed, Subject: "{{data.releaseTitle", Text: "x"},
			[]string{"subject:syntax"}},
		{"unknown variable", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: "{{data.apiKey}}", HTML: "{{nope}}"},
			[]string{"text:unknown_variable", "html:unknown_variable"}},
		{"sanitised field is not in the context", contract.Template{EventType: contract.DownloadFailed, Subject: "x", Text: "{{data.reason}}"},
			[]string{"text:unknown_variable"}},
		{"item field outside its section", contract.Template{EventType: contract.Grabbed, Subject: "{{itemId}}", Text: "x"},
			[]string{"subject:unknown_variable"}},
		{"method lookup", contract.Template{EventType: contract.Grabbed, Subject: "{{data.releaseTitle.Len}}", Text: "x"},
			[]string{"subject:unknown_variable"}},
		{"object as a value", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: "{{data.targets}} {{data}}"},
			[]string{"text:not_scalar", "text:not_scalar"}},
		{"partial", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: "{{> /etc/passwd}}"},
			[]string{"text:partial_not_allowed"}},
		{"unknown section", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: "{{#secrets}}{{.}}{{/secrets}}"},
			[]string{"text:unknown_variable"}},
		{"required parts", contract.Template{EventType: contract.Grabbed, Subject: " ", Text: ""},
			[]string{"subject:required", "text:required"}},
		{"too large", contract.Template{EventType: contract.Grabbed, Subject: "x", Text: strings.Repeat("a", maxTextBytes+1)},
			[]string{"text:too_large"}},
		{"unknown event type", contract.Template{EventType: "file.retagged", Subject: "x", Text: "x"},
			[]string{"eventType:unknown_event_type"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := templateCodes(ValidateTemplate(test.t)); !slices.Equal(got, test.want) && (len(got) != 0 || len(test.want) != 0) {
				t.Fatalf("errors = %v, want %v", got, test.want)
			}
		})
	}
}

func TestTemplateContextHoldsOnlyDeclaredFields(t *testing.T) {
	context, err := templateContext(hostileEvent())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(context)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"synthetic-upstream-key", "synthetic-unlisted-field", "reason", "apiKey"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("template context contains %q: %s", forbidden, encoded)
		}
	}
	// A stale override that slipped past validation still cannot render.
	_, err = Render(contract.Template{EventType: contract.DownloadFailed, Subject: "x", Text: "{{> partial}}"}, hostileEvent())
	if err == nil {
		t.Fatal("rendered a template with a partial")
	}
	if got := TemplateFor([]contract.Template{{EventType: contract.Grabbed, Subject: "custom", Text: "custom"}}, contract.Grabbed); got.Subject != "custom" {
		t.Fatalf("override ignored: %+v", got)
	}
	if got := TemplateFor(nil, contract.Grabbed); got != DefaultTemplate(contract.Grabbed) {
		t.Fatalf("default not used: %+v", got)
	}
}

func TestStagedRequestTemplateRendering(t *testing.T) {
	tmpl := contract.Template{
		EventType: contract.RequestFulfilmentFailed,
		Subject:   "Request {{data.requestId}}\r\n{{data.state}}",
		Text:      "{{data.reason}} {{subject.slot}} {{data}}",
		HTML:      "<b>{{subject.slot}} {{{subject.slot}}} {{&subject.slot}}</b>",
	}
	if errs := ValidateStagedTemplate(tmpl); !slices.Equal(templateCodes(errs), []string{"text:not_scalar"}) {
		t.Fatalf("invalid request template: %v", errs)
	}
	tmpl.Text = "{{data.reason}} {{subject.slot}}"
	if errs := ValidateStagedTemplate(tmpl); len(errs) != 0 {
		t.Fatal(errs)
	}
	event := SyntheticEvent(tmpl.EventType, contract.Instance{}, time.Now())
	event.Subject.Slot = "<tv&hd>"
	event.Data = json.RawMessage(`{"requestId":"5","state":"blocked","reason":"monitoring_conflict","path":"/fixture/private"}`)
	rendered, err := Render(tmpl, event)
	if err != nil {
		t.Fatal(err)
	}
	if rendered.Subject != "Request 5 blocked" || rendered.Text != "monitoring_conflict <tv&hd>" ||
		rendered.HTML != "<b>&lt;tv&amp;hd&gt; &lt;tv&amp;hd&gt; &lt;tv&amp;hd&gt;</b>" {
		t.Fatalf("rendered = %+v", rendered)
	}
	ctx, err := templateContext(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := ctx["data"].(map[string]any)["path"]; exists {
		t.Fatal("an undeclared request field entered the template context")
	}
}
