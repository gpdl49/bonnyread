package settingspreview

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Issue codes reported per endpoint.
const (
	IssueUnavailable        = "unavailable"
	IssueUpstreamAuthFailed = "upstream_auth_failed"
	IssueInvalidResponse    = "invalid_response"
	IssueIncompleteRecord   = "incomplete_record"
	IssueTruncated          = "truncated"
	IssueCredentialWithheld = "credential_withheld"
)

// Bonnyread targets. Only movie-library, single-indexer and single-downloader
// concepts exist; everything else is manual or unsupported.
const (
	TargetMovieRoot       = "library.movieRoot"
	TargetRenameMovies    = "naming.renameMovies"
	TargetMovieFile       = "naming.movieFile"
	TargetMovieFolder     = "naming.movieFolder"
	TargetReplaceIllegal  = "naming.replaceIllegalCharacters"
	TargetHardlinks       = "import.hardlinks"
	TargetImportExtras    = "import.extras"
	TargetExtraExtensions = "import.extraExtensions"
	TargetQualityProfile  = "profiles.quality"
	TargetDelayProfile    = "profiles.delay"
	TargetIndexer         = "indexer"
	TargetIndexerOrigin   = "indexer.origin"
	TargetIndexerKey      = "indexer.apiKey"
	TargetDownloader      = "downloader"
	TargetDownloaderAddr  = "downloader.origin"
	TargetDownloaderKey   = "downloader.apiKey"
)

const (
	maxItems   = 100
	maxPath    = 1024
	maxFormat  = 256
	maxLabel   = 64
	maxListLen = 512
)

type builder struct {
	fields  []gen.SettingsPreviewField
	issues  map[string]map[string]bool
	secrets []string
}

func newBuilder(key string) *builder {
	return &builder{issues: map[string]map[string]bool{}, secrets: []string{key}}
}

func (b *builder) issue(endpoint, code string) {
	if b.issues[endpoint] == nil {
		b.issues[endpoint] = map[string]bool{}
	}
	b.issues[endpoint][code] = true
}

func (b *builder) secret(value string) {
	if value != "" {
		b.secrets = append(b.secrets, value)
	}
}

func (b *builder) add(endpoint, field string, status gen.SettingsPreviewFieldStatus, target string, value *string) {
	f := gen.SettingsPreviewField{Endpoint: endpoint, Field: field, Status: status, Value: value}
	if target != "" && status != gen.Unsupported {
		t := target
		f.Target = &t
	}
	if status == gen.Unsupported {
		f.Value = nil
	}
	b.fields = append(b.fields, f)
}

func (b *builder) credential(endpoint, field string, status gen.SettingsPreviewFieldStatus, target string) {
	b.add(endpoint, field, status, target, nil)
	yes := true
	b.fields[len(b.fields)-1].RequiresCredential = &yes
}

// finish withholds any value that contains a secret observed in the request
// credential or in source credential fields, then freezes ordering.
func (b *builder) finish(source gen.SettingsSource, version string) gen.SettingsPreview {
	preview := gen.SettingsPreview{Source: source, Version: version, Fields: []gen.SettingsPreviewField{}}
	preview.Issues = []struct {
		Code     string `json:"code"`
		Endpoint string `json:"endpoint"`
	}{}
	for _, f := range b.fields {
		if f.Value != nil && b.leaks(*f.Value) {
			f.Value = nil
			b.issue(f.Endpoint, IssueCredentialWithheld)
		}
		preview.Fields = append(preview.Fields, f)
	}
	for _, endpoint := range endpoints {
		codes := b.issues[endpoint]
		for _, code := range []string{IssueUpstreamAuthFailed, IssueUnavailable, IssueInvalidResponse, IssueIncompleteRecord, IssueTruncated, IssueCredentialWithheld} {
			if codes[code] {
				preview.Issues = append(preview.Issues, struct {
					Code     string `json:"code"`
					Endpoint string `json:"endpoint"`
				}{Code: code, Endpoint: endpoint})
			}
		}
	}
	return preview
}

func (b *builder) leaks(value string) bool {
	lower := strings.ToLower(value)
	for _, s := range b.secrets {
		if strings.Contains(value, s) || strings.Contains(lower, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// Sanitizers. Each returns nil when the value cannot be shown safely.

func boolValue(v *bool) *string {
	if v == nil {
		return nil
	}
	s := strconv.FormatBool(*v)
	return &s
}

func intValue(v *int64, lo, hi int64) *string {
	if v == nil || *v < lo || *v > hi {
		return nil
	}
	s := strconv.FormatInt(*v, 10)
	return &s
}

// printable rejects empty, oversized, invalid or control-bearing text and
// embedded URLs, which may carry credentials.
func printable(s string, max int) bool {
	return !strings.Contains(s, "://") && printableRunes(s, max)
}

func printableRunes(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

var labelPattern = regexp.MustCompile(`^[\p{L}\p{N} ._+()\[\]'-]+$`)

func labelValue(s *string) *string {
	if s == nil || !printable(*s, maxLabel) || utf8.RuneCountInString(*s) > maxLabel || !labelPattern.MatchString(*s) {
		return nil
	}
	v := *s
	return &v
}

var formatPattern = regexp.MustCompile(`^[\p{L}\p{N} {}()\[\]._:+'#-]+$`)

func formatValue(s *string) *string {
	if s == nil || !printable(*s, maxFormat) || !formatPattern.MatchString(*s) {
		return nil
	}
	v := *s
	return &v
}

var windowsRoot = regexp.MustCompile(`^[A-Za-z]:\\`)

func pathValue(s *string) *string {
	if s == nil || !printable(*s, maxPath) || strings.ContainsAny(*s, "?#%") {
		return nil
	}
	if !strings.HasPrefix(*s, "/") && !windowsRoot.MatchString(*s) {
		return nil
	}
	v := *s
	return &v
}

var identPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,39}$`)

func identValue(s *string) *string {
	if s == nil || !identPattern.MatchString(*s) {
		return nil
	}
	v := *s
	return &v
}

func protocolValue(s *string) *string {
	if s == nil || (*s != "usenet" && *s != "torrent") {
		return nil
	}
	v := *s
	return &v
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

func hostValue(s *string) *string {
	if s == nil || len(*s) > 253 {
		return nil
	}
	h := *s
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		v := ip.String()
		return &v
	}
	if !hostPattern.MatchString(h) {
		return nil
	}
	v := strings.ToLower(h)
	return &v
}

// originValue reduces a configured URL to scheme://host[:port]. exact reports
// whether the URL was already origin-only.
func originValue(s *string) (value *string, exact bool) {
	if s == nil || !printableRunes(*s, maxPath) {
		return nil, false
	}
	u, err := url.Parse(*s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(*s, "@") {
		return nil, false
	}
	host := hostValue(ptr(u.Hostname()))
	if host == nil {
		return nil, false
	}
	hostport := *host
	if strings.Contains(hostport, ":") {
		hostport = "[" + hostport + "]"
	}
	if port := u.Port(); port != "" {
		if !validPort(port) {
			return nil, false
		}
		hostport += ":" + port
	}
	v := u.Scheme + "://" + hostport
	return &v, u.Path == "" || u.Path == "/"
}

var extPattern = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

func extensionsValue(s *string) *string {
	if s == nil || len(*s) > maxListLen {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.Split(*s, ",") {
		ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "."))
		if ext == "" {
			continue
		}
		if !extPattern.MatchString(ext) {
			return nil
		}
		if !seen[ext] {
			seen[ext] = true
			out = append(out, ext)
		}
	}
	if len(out) == 0 {
		return nil
	}
	v := strings.Join(out, ",")
	return &v
}

func ptr[T any](v T) *T { return &v }

func at(id int64, name string) string {
	return "[" + strconv.FormatInt(id, 10) + "]." + name
}
