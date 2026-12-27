package app

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// TestProfileRegexTestHTTP exercises POST /api/v1/profiles/test/regex
// (PRF-091) through the contract-validated handler.
func TestProfileRegexTestHTTP(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)

	result := namingBody[gen.ProfileRegexTest](t, send("POST", "profiles/test/regex", gen.ProfileRegexTestRequest{
		Pattern: `\b(?<source>bluray|web-?dl)\b[\p{IsGreek}]?`,
		Samples: []string{"Lantern.Harbor.2024.1080p.BluRay.x264", "Lantern Harbor 2024 web-dl", "Lantern.Harbor.2024.HDTV"},
	}, "", 200))
	if result.CompileError != nil || result.NormalizedPattern == nil || len(result.Results) != 3 {
		t.Fatalf("result = %+v", result)
	}
	// The .NET named block is normalised to a code-point range.
	if got := *result.NormalizedPattern; got == "" || got == `\b(?<source>bluray|web-?dl)\b[\p{IsGreek}]?` {
		t.Fatalf("normalised = %q", got)
	}
	first := result.Results[0]
	var source *gen.ProfileRegexGroup
	for i := range first.Groups {
		if first.Groups[i].Name == "source" {
			source = &first.Groups[i]
		}
	}
	if !first.Matched || first.TimedOut || source == nil || source.Value == nil || *source.Value != "BluRay" || *source.Index != 26 {
		t.Fatalf("first = %+v", first)
	}
	if !result.Results[1].Matched || result.Results[2].Matched || len(result.Results[2].Groups) != 0 {
		t.Fatalf("results = %+v", result.Results)
	}

	broken := namingBody[gen.ProfileRegexTest](t, send("POST", "profiles/test/regex",
		gen.ProfileRegexTestRequest{Pattern: `(unclosed`, Samples: []string{"x"}}, "", 200))
	if broken.CompileError == nil || len(broken.Results) != 0 || broken.NormalizedPattern != nil {
		t.Fatalf("broken = %+v", broken)
	}
	block := namingBody[gen.ProfileRegexTest](t, send("POST", "profiles/test/regex",
		gen.ProfileRegexTestRequest{Pattern: `\p{IsNotABlock}`, Samples: []string{"x"}}, "", 200))
	if block.CompileError == nil {
		t.Fatalf("unknown block = %+v", block)
	}
	send("POST", "profiles/test/regex", gen.ProfileRegexTestRequest{Pattern: "x", Samples: []string{}}, "", 400)
}
