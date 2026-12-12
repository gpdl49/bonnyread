package settingspreview

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Each reader decodes a typed subset of one endpoint. Unknown upstream
// properties are dropped at decode time and never replayed. A reader returns
// false when the payload shape is unusable; the endpoint then becomes an
// invalid_response issue and contributes no fields.

type identified interface{ key() *int64 }

// records decodes an array, rejects missing or duplicate ids, orders by id and
// caps the count.
func records[T identified](b *builder, endpoint string, raw json.RawMessage) ([]T, bool) {
	var items []T
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, false
	}
	seen := map[int64]bool{}
	for _, item := range items {
		id := item.key()
		if id == nil || *id < 1 || seen[*id] {
			return nil, false
		}
		seen[*id] = true
	}
	slices.SortFunc(items, func(a, c T) int {
		switch x, y := *a.key(), *c.key(); {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	})
	if len(items) > maxItems {
		items = items[:maxItems]
		b.issue(endpoint, IssueTruncated)
	}
	return items, true
}

func object(raw json.RawMessage, dst any) bool {
	trimmed := strings.TrimSpace(string(raw))
	return strings.HasPrefix(trimmed, "{") && json.Unmarshal(raw, dst) == nil
}

type rootFolder struct {
	ID         *int64  `json:"id"`
	Path       *string `json:"path"`
	Accessible *bool   `json:"accessible"`
}

func (r rootFolder) key() *int64 { return r.ID }

func readRootFolders(b *builder, spec sourceSpec, raw json.RawMessage) bool {
	items, ok := records[rootFolder](b, epRootFolder, raw)
	if !ok {
		return false
	}
	for _, r := range items {
		field := at(*r.ID, "path")
		if !spec.movies {
			b.add(epRootFolder, field, gen.Unsupported, "", nil)
			continue
		}
		value := pathValue(r.Path)
		if r.Path == nil {
			b.issue(epRootFolder, IssueIncompleteRecord)
		}
		status := gen.Manual
		if len(items) == 1 && value != nil && r.Accessible != nil && *r.Accessible {
			status = gen.Mapped
		}
		b.add(epRootFolder, field, status, TargetMovieRoot, value)
	}
	return true
}

type naming struct {
	ReplaceIllegal        *bool   `json:"replaceIllegalCharacters"`
	RenameMovies          *bool   `json:"renameMovies"`
	StandardMovieFormat   *string `json:"standardMovieFormat"`
	MovieFolderFormat     *string `json:"movieFolderFormat"`
	RenameEpisodes        *bool   `json:"renameEpisodes"`
	StandardEpisodeFormat *string `json:"standardEpisodeFormat"`
	SeasonFolderFormat    *string `json:"seasonFolderFormat"`
}

func readNaming(b *builder, spec sourceSpec, raw json.RawMessage) bool {
	var n naming
	if !object(raw, &n) {
		return false
	}
	if n.ReplaceIllegal != nil {
		b.add(epNaming, "replaceIllegalCharacters", gen.Manual, TargetReplaceIllegal, boolValue(n.ReplaceIllegal))
	}
	if spec.movies {
		if n.RenameMovies == nil || n.StandardMovieFormat == nil || n.MovieFolderFormat == nil {
			b.issue(epNaming, IssueIncompleteRecord)
		}
		if n.RenameMovies != nil {
			b.add(epNaming, "renameMovies", gen.Manual, TargetRenameMovies, boolValue(n.RenameMovies))
		}
		if n.StandardMovieFormat != nil {
			b.add(epNaming, "standardMovieFormat", gen.Manual, TargetMovieFile, formatValue(n.StandardMovieFormat))
		}
		if n.MovieFolderFormat != nil {
			b.add(epNaming, "movieFolderFormat", gen.Manual, TargetMovieFolder, formatValue(n.MovieFolderFormat))
		}
		return true
	}
	for _, f := range []struct {
		name    string
		present bool
	}{
		{"renameEpisodes", n.RenameEpisodes != nil},
		{"standardEpisodeFormat", n.StandardEpisodeFormat != nil},
		{"seasonFolderFormat", n.SeasonFolderFormat != nil},
	} {
		if f.present {
			b.add(epNaming, f.name, gen.Unsupported, "", nil)
		}
	}
	return true
}

type mediaManagement struct {
	CreateEmptyMovieFolders  *bool   `json:"createEmptyMovieFolders"`
	CreateEmptySeriesFolders *bool   `json:"createEmptySeriesFolders"`
	CopyUsingHardlinks       *bool   `json:"copyUsingHardlinks"`
	ImportExtraFiles         *bool   `json:"importExtraFiles"`
	ExtraFileExtensions      *string `json:"extraFileExtensions"`
}

func readMediaManagement(b *builder, spec sourceSpec, raw json.RawMessage) bool {
	var m mediaManagement
	if !object(raw, &m) {
		return false
	}
	if m.CopyUsingHardlinks == nil || m.ImportExtraFiles == nil {
		b.issue(epMedia, IssueIncompleteRecord)
	}
	if m.CopyUsingHardlinks != nil {
		b.add(epMedia, "copyUsingHardlinks", gen.Manual, TargetHardlinks, boolValue(m.CopyUsingHardlinks))
	}
	if m.ImportExtraFiles != nil {
		b.add(epMedia, "importExtraFiles", gen.Manual, TargetImportExtras, boolValue(m.ImportExtraFiles))
	}
	if m.ExtraFileExtensions != nil {
		b.add(epMedia, "extraFileExtensions", gen.Manual, TargetExtraExtensions, extensionsValue(m.ExtraFileExtensions))
	}
	if spec.movies && m.CreateEmptyMovieFolders != nil {
		b.add(epMedia, "createEmptyMovieFolders", gen.Unsupported, "", nil)
	}
	if !spec.movies && m.CreateEmptySeriesFolders != nil {
		b.add(epMedia, "createEmptySeriesFolders", gen.Unsupported, "", nil)
	}
	return true
}

type quality struct {
	ID   *int64  `json:"id"`
	Name *string `json:"name"`
}

type qualityItem struct {
	Quality *quality      `json:"quality"`
	Items   []qualityItem `json:"items"`
	Allowed *bool         `json:"allowed"`
}

type qualityProfile struct {
	ID             *int64        `json:"id"`
	Name           *string       `json:"name"`
	UpgradeAllowed *bool         `json:"upgradeAllowed"`
	Cutoff         *int64        `json:"cutoff"`
	Items          []qualityItem `json:"items"`
}

func (q qualityProfile) key() *int64 { return q.ID }

// allowedQualities flattens allowed qualities. Group names are free text and
// are not used; only member quality names are shown.
func allowedQualities(items []qualityItem, names map[int64]string, out *[]string) bool {
	for _, item := range items {
		switch {
		case item.Quality != nil:
			label := labelValue(item.Quality.Name)
			if item.Quality.ID == nil || label == nil {
				return false
			}
			names[*item.Quality.ID] = *label
			if item.Allowed != nil && *item.Allowed {
				*out = append(*out, *label)
			}
		case len(item.Items) > 0:
			var group []string
			if !allowedQualities(item.Items, names, &group) {
				return false
			}
			if item.Allowed != nil && *item.Allowed {
				*out = append(*out, group...)
			}
		}
	}
	return true
}

func readQualityProfiles(b *builder, spec sourceSpec, raw json.RawMessage) bool {
	items, ok := records[qualityProfile](b, epQuality, raw)
	if !ok {
		return false
	}
	for _, p := range items {
		id := *p.ID
		if !spec.movies {
			b.add(epQuality, at(id, "name"), gen.Unsupported, "", nil)
			continue
		}
		b.add(epQuality, at(id, "name"), gen.Manual, TargetQualityProfile, labelValue(p.Name))
		b.add(epQuality, at(id, "upgradeAllowed"), gen.Manual, TargetQualityProfile, boolValue(p.UpgradeAllowed))
		names := map[int64]string{}
		var allowed []string
		var allowedValue *string
		if allowedQualities(p.Items, names, &allowed) {
			if joined := strings.Join(allowed, ", "); joined != "" && len(joined) <= maxListLen {
				allowedValue = &joined
			}
		} else {
			b.issue(epQuality, IssueIncompleteRecord)
		}
		b.add(epQuality, at(id, "items"), gen.Manual, TargetQualityProfile, allowedValue)
		var cutoff *string
		if p.Cutoff != nil {
			if name, ok := names[*p.Cutoff]; ok {
				cutoff = &name
			}
		}
		b.add(epQuality, at(id, "cutoff"), gen.Manual, TargetQualityProfile, cutoff)
		if p.Name == nil || p.UpgradeAllowed == nil || p.Cutoff == nil {
			b.issue(epQuality, IssueIncompleteRecord)
		}
	}
	return true
}

type delayProfile struct {
	ID                *int64          `json:"id"`
	Order             *int64          `json:"order"`
	PreferredProtocol *string         `json:"preferredProtocol"`
	EnableUsenet      *bool           `json:"enableUsenet"`
	EnableTorrent     *bool           `json:"enableTorrent"`
	UsenetDelay       *int64          `json:"usenetDelay"`
	TorrentDelay      *int64          `json:"torrentDelay"`
	Tags              json.RawMessage `json:"tags"`
}

func (d delayProfile) key() *int64 { return d.ID }

func readDelayProfiles(b *builder, spec sourceSpec, raw json.RawMessage) bool {
	items, ok := records[delayProfile](b, epDelay, raw)
	if !ok {
		return false
	}
	for _, d := range items {
		id := *d.ID
		if !spec.movies {
			b.add(epDelay, at(id, "usenetDelay"), gen.Unsupported, "", nil)
			continue
		}
		var tags []int64
		tagged := len(d.Tags) > 0 && string(d.Tags) != "null" && (json.Unmarshal(d.Tags, &tags) != nil || len(tags) > 0)
		status := gen.Manual
		if tagged {
			// Tag scoping has no Bonnyread equivalent.
			status = gen.Unsupported
		}
		b.add(epDelay, at(id, "preferredProtocol"), status, TargetDelayProfile, protocolValue(d.PreferredProtocol))
		b.add(epDelay, at(id, "enableUsenet"), status, TargetDelayProfile, boolValue(d.EnableUsenet))
		b.add(epDelay, at(id, "usenetDelay"), status, TargetDelayProfile, intValue(d.UsenetDelay, 0, 1<<31-1))
		if d.EnableTorrent != nil {
			b.add(epDelay, at(id, "enableTorrent"), gen.Unsupported, "", nil)
		}
		if d.TorrentDelay != nil {
			b.add(epDelay, at(id, "torrentDelay"), gen.Unsupported, "", nil)
		}
		if tagged {
			b.add(epDelay, at(id, "tags"), gen.Unsupported, "", nil)
		}
	}
	return true
}

// Connection resources. Only allowlisted field names are read; every other
// provider field is dropped. Credential-like fields are recorded as secrets
// for the final leak guard and surfaced as re-entry references only.

type providerField struct {
	Name    *string         `json:"name"`
	Value   json.RawMessage `json:"value"`
	Privacy *string         `json:"privacy"`
}

type connection struct {
	ID                      *int64          `json:"id"`
	Implementation          *string         `json:"implementation"`
	Protocol                *string         `json:"protocol"`
	Enable                  *bool           `json:"enable"`
	EnableRss               *bool           `json:"enableRss"`
	EnableAutomaticSearch   *bool           `json:"enableAutomaticSearch"`
	EnableInteractiveSearch *bool           `json:"enableInteractiveSearch"`
	Fields                  []providerField `json:"fields"`
}

func (c connection) key() *int64 { return c.ID }

var sensitiveName = regexp.MustCompile(`(?i)(key|pass|secret|token|cookie|auth|cred|session|user|login|rss|passkey|pid|uid|hash)`)

// credentialFields lists the allowlisted credential names that become
// re-entry references, in output order.
var credentialFields = []string{"apiKey", "username", "password"}

type connFields struct {
	strings     map[string]*string
	ints        map[string]*int64
	bools       map[string]*bool
	credentials []string
}

func (b *builder) scanFields(fields []providerField) connFields {
	out := connFields{strings: map[string]*string{}, ints: map[string]*int64{}, bools: map[string]*bool{}}
	present := map[string]bool{}
	for _, f := range fields {
		if f.Name == nil {
			continue
		}
		name := *f.Name
		var s string
		isString := json.Unmarshal(f.Value, &s) == nil
		sensitive := sensitiveName.MatchString(name) ||
			(f.Privacy != nil && *f.Privacy != "" && *f.Privacy != "normal")
		if sensitive {
			if isString {
				b.secret(s)
			}
			if slices.Contains(credentialFields, name) {
				present[name] = true
			}
			continue
		}
		switch {
		case isString:
			out.strings[name] = &s
		default:
			var n int64
			var v bool
			if json.Unmarshal(f.Value, &n) == nil {
				out.ints[name] = &n
			} else if json.Unmarshal(f.Value, &v) == nil {
				out.bools[name] = &v
			}
		}
	}
	for _, name := range credentialFields {
		if present[name] {
			out.credentials = append(out.credentials, name)
		}
	}
	return out
}

func enabled(c connection) bool {
	for _, v := range []*bool{c.Enable, c.EnableRss, c.EnableAutomaticSearch, c.EnableInteractiveSearch} {
		if v != nil && *v {
			return true
		}
	}
	return false
}

func readIndexers(b *builder, _ sourceSpec, raw json.RawMessage) bool {
	items, ok := records[connection](b, epIndexer, raw)
	if !ok {
		return false
	}
	scanned := make([]connFields, len(items))
	eligible := 0
	for i, c := range items {
		scanned[i] = b.scanFields(c.Fields)
		if isNewznab(c) && enabled(c) {
			eligible++
		}
	}
	for i, c := range items {
		id := *c.ID
		fields := scanned[i]
		impl := identValue(c.Implementation)
		if !isNewznab(c) {
			b.add(epIndexer, at(id, "implementation"), gen.Unsupported, "", nil)
			continue
		}
		status := gen.Manual
		if eligible == 1 && enabled(c) {
			status = gen.Mapped
		}
		b.add(epIndexer, at(id, "implementation"), status, TargetIndexer, impl)
		b.add(epIndexer, at(id, "protocol"), status, TargetIndexer, protocolValue(c.Protocol))
		if base, ok := fields.strings["baseUrl"]; ok {
			value, exact := originValue(base)
			fieldStatus := status
			if !exact {
				fieldStatus = gen.Manual
			}
			b.add(epIndexer, at(id, "fields.baseUrl"), fieldStatus, TargetIndexerOrigin, value)
		} else {
			b.issue(epIndexer, IssueIncompleteRecord)
		}
		for _, name := range fields.credentials {
			target := ""
			if name == "apiKey" {
				target = TargetIndexerKey
			}
			b.credential(epIndexer, at(id, "fields."+name), gen.Manual, target)
		}
	}
	return true
}

func isNewznab(c connection) bool {
	return c.Implementation != nil && *c.Implementation == "Newznab" &&
		c.Protocol != nil && *c.Protocol == "usenet"
}

func readDownloadClients(b *builder, _ sourceSpec, raw json.RawMessage) bool {
	items, ok := records[connection](b, epDownload, raw)
	if !ok {
		return false
	}
	for _, c := range items {
		id := *c.ID
		fields := b.scanFields(c.Fields)
		// Bonnyread drives NZBFast through its native API. A SABnzbd-compatible
		// entry may point at the same daemon, but the origin always needs review.
		if c.Implementation == nil || *c.Implementation != "Sabnzbd" || c.Protocol == nil || *c.Protocol != "usenet" {
			b.add(epDownload, at(id, "implementation"), gen.Unsupported, "", nil)
			continue
		}
		b.add(epDownload, at(id, "implementation"), gen.Manual, TargetDownloader, identValue(c.Implementation))
		b.add(epDownload, at(id, "enable"), gen.Manual, TargetDownloader, boolValue(c.Enable))
		if host, ok := fields.strings["host"]; ok {
			b.add(epDownload, at(id, "fields.host"), gen.Manual, TargetDownloaderAddr, hostValue(host))
		} else {
			b.issue(epDownload, IssueIncompleteRecord)
		}
		if port, ok := fields.ints["port"]; ok {
			b.add(epDownload, at(id, "fields.port"), gen.Manual, TargetDownloaderAddr, intValue(port, 1, 65535))
		}
		if tls, ok := fields.bools["useSsl"]; ok {
			b.add(epDownload, at(id, "fields.useSsl"), gen.Manual, TargetDownloaderAddr, boolValue(tls))
		}
		if _, ok := fields.strings["urlBase"]; ok {
			// Free-text path; shown only as a reference.
			b.add(epDownload, at(id, "fields.urlBase"), gen.Manual, TargetDownloaderAddr, nil)
		}
		for _, name := range fields.credentials {
			target := ""
			if name == "apiKey" {
				target = TargetDownloaderKey
			}
			b.credential(epDownload, at(id, "fields."+name), gen.Manual, target)
		}
	}
	return true
}
