package naming

// radarrDivergences lists the upstream Radarr cases where Render deliberately
// gives something else, with the rule that causes it. SPEC.md explains the
// rules.
var radarrDivergences = map[string]struct{ want, why string }{
	"CustomFormatsFixture/should_not_replace_custom_formats_due_to_invalid_token/1": {
		want: "{Custom Formats-}",
		why:  "Radarr leaves text that is not a token as it is; Render must replace the colon and warns of stray braces",
	},
	"CustomFormatsFixture/should_not_replace_custom_formats_due_to_invalid_token/2": {
		want: "{Custom Formats-}",
		why:  "as above",
	},
	"FileNameBuilderFixture/should_use_Radarr_as_release_group_when_not_available/1": {
		want: "",
		why:  "Render does not invent a release group; an empty file name is an empty path",
	},
	"FileNameBuilderFixture/should_format_subtitle_languages_all/7": {
		want: "[EN+NL+DE]End",
		why:  "the trailing \"+\" wildcard is not supported: the argument is ignored with invalid_args",
	},
}
