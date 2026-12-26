package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// ExternalRef is a provider reference such as tmdb:movie:603 (DOM-006,
// DOM-097). Provider is validated against the compiled-in registry.
type ExternalRef struct {
	Provider  string `json:"provider"`
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

// String is the provider:namespace:value form stored as Intent.list_entry_ref.
func (r ExternalRef) String() string { return r.Provider + ":" + r.Namespace + ":" + r.Value }

// ParseExternalRef inverts String.
func ParseExternalRef(raw string) (ExternalRef, error) {
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ExternalRef{}, fmt.Errorf("invalid external reference %q", raw)
	}
	return ExternalRef{Provider: parts[0], Namespace: parts[1], Value: parts[2]}, nil
}

// identityProviders are the metadata identity providers whose references
// can key an ExternalID or an Exclusion (DOM-006). Adding one needs no
// migration.
var identityProviders = map[string][]string{
	"tmdb": {"movie", "tv"},
	"tvdb": {"series", "season", "episode"},
	"imdb": {"title"},
}

// ValidateExternalRef checks a reference against the provider registry.
func ValidateExternalRef(r ExternalRef) error {
	namespaces, ok := identityProviders[r.Provider]
	if !ok {
		return fmt.Errorf("unknown provider %q", r.Provider)
	}
	if !slices.Contains(namespaces, r.Namespace) {
		return fmt.Errorf("provider %q has no namespace %q", r.Provider, r.Namespace)
	}
	if strings.TrimSpace(r.Value) == "" || len(r.Value) > 64 {
		return errors.New("external reference value must be 1 to 64 characters")
	}
	return nil
}

// ListEntry is one entry an import list reported.
type ListEntry struct {
	Ref   ExternalRef
	Title string
	Year  int
}

// ErrProviderUnavailable means that a registered list provider has no
// implementation in this build: its account, licence or API terms are not
// settled yet. Lists of such a provider cannot be created.
var ErrProviderUnavailable = errors.New("import list provider is not available in this build")

// HTTPDoer is the outbound client a provider fetches through: the shared
// egress policy client (internal/httpx) in production.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// ListProvider fetches the entries of one import list (DOM-096).
type ListProvider interface {
	// Kinds are the media kinds the provider can list.
	Kinds() []string
	// Validate checks the list's non-secret settings.
	Validate(settings map[string]any) error
	// Fetch returns every current entry. An error makes the whole sync skip
	// retraction (DOM-094).
	Fetch(ctx context.Context, client HTTPDoer, kind string, settings map[string]any) ([]ListEntry, error)
	// Watchlist providers produce per-user watchlist intents (DOM-096).
	Watchlist() bool
}

// listProviders is the compiled-in import-list provider registry (DOM-006).
// Only custom_json is implemented in P1; the others are registered so that
// their names are reserved and refused with ErrProviderUnavailable.
var listProviders = map[string]ListProvider{
	"custom_json":        customJSON{},
	"trakt":              unavailable{kinds: []string{"movie", "tv"}},
	"plex_watchlist":     unavailable{kinds: []string{"movie", "tv"}, watchlist: true},
	"jellyfin_watchlist": unavailable{kinds: []string{"movie", "tv"}, watchlist: true},
	"imdb":               unavailable{kinds: []string{"movie", "tv"}},
	"tmdb_list":          unavailable{kinds: []string{"movie", "tv"}},
	"anilist":            unavailable{kinds: []string{"tv"}},
	"mal":                unavailable{kinds: []string{"tv"}},
	"simkl":              unavailable{kinds: []string{"movie", "tv"}},
	"rss":                unavailable{kinds: []string{"movie", "tv"}},
	"lastfm":             unavailable{kinds: []string{"music"}},
	"spotify":            unavailable{kinds: []string{"music"}},
	"musicbrainz_series": unavailable{kinds: []string{"music"}},
	"hardcover":          unavailable{kinds: []string{"book"}},
	"stashdb_filter":     unavailable{kinds: []string{"adult"}},
}

// ListProviderFor returns the registered provider, or an error for an
// unknown name. A known but unimplemented provider returns
// ErrProviderUnavailable.
func ListProviderFor(name string) (ListProvider, error) {
	p, ok := listProviders[name]
	if !ok {
		return nil, fmt.Errorf("unknown import list provider %q", name)
	}
	if _, missing := p.(unavailable); missing {
		return nil, fmt.Errorf("%w: %s", ErrProviderUnavailable, name)
	}
	return p, nil
}

// ListProviderNames returns every registered provider name, sorted.
func ListProviderNames() []string {
	names := make([]string, 0, len(listProviders))
	for name := range listProviders {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// ListProviderInfo returns a registered provider's media kinds and whether
// it is a per-user watchlist, whether or not this build implements it.
func ListProviderInfo(name string) (kinds []string, watchlist, ok bool) {
	p, ok := listProviders[name]
	if !ok {
		return nil, false, false
	}
	return slices.Clone(p.Kinds()), p.Watchlist(), true
}

// ListProviderAvailable reports whether this build implements the provider.
func ListProviderAvailable(name string) bool {
	_, err := ListProviderFor(name)
	return err == nil
}

type unavailable struct {
	kinds     []string
	watchlist bool
}

func (u unavailable) Kinds() []string             { return u.kinds }
func (unavailable) Validate(map[string]any) error { return ErrProviderUnavailable }
func (u unavailable) Watchlist() bool             { return u.watchlist }
func (unavailable) Fetch(context.Context, HTTPDoer, string, map[string]any) ([]ListEntry, error) {
	return nil, ErrProviderUnavailable
}

// customJSON reads a JSON array from an admin-configured URL, in the shape
// Radarr and Sonarr custom lists use: objects with tmdbId (movies) or tvdbId
// (TV) and optionally imdbId, title and year.
type customJSON struct{}

// maxCustomListEntries bounds one fetch.
const maxCustomListEntries = 10000

func (customJSON) Kinds() []string { return []string{"movie", "tv"} }
func (customJSON) Watchlist() bool { return false }

func (customJSON) Validate(settings map[string]any) error {
	raw, _ := settings["url"].(string)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("custom_json needs an http or https url without credentials")
	}
	for key := range settings {
		if key != "url" {
			return fmt.Errorf("custom_json has no setting %q", key)
		}
	}
	return nil
}

func (c customJSON) Fetch(ctx context.Context, client HTTPDoer, kind string, settings map[string]any) ([]ListEntry, error) {
	if err := c.Validate(settings); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, settings["url"].(string), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("custom_json list returned HTTP %d", resp.StatusCode)
	}
	return ParseCustomJSON(resp.Body, kind)
}

type flexibleID string

func (f *flexibleID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err == nil {
		*f = flexibleID(n.String())
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return errors.New("id must be a number or a string")
	}
	*f = flexibleID(strings.TrimSpace(s))
	return nil
}

// ParseCustomJSON decodes a custom_json body for kind. Entries without an id
// for the kind are skipped; duplicates collapse to the first.
func ParseCustomJSON(r io.Reader, kind string) ([]ListEntry, error) {
	var raw []struct {
		TMDbID flexibleID `json:"tmdbId"`
		TVDbID flexibleID `json:"tvdbId"`
		IMDbID flexibleID `json:"imdbId"`
		Title  string     `json:"title"`
		Year   int        `json:"year"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("custom_json body: %w", err)
	}
	if len(raw) > maxCustomListEntries {
		return nil, fmt.Errorf("custom_json list has more than %d entries", maxCustomListEntries)
	}
	seen := map[ExternalRef]bool{}
	var out []ListEntry
	for _, e := range raw {
		var ref ExternalRef
		switch {
		case kind == "movie" && validNumericID(string(e.TMDbID)):
			ref = ExternalRef{"tmdb", "movie", string(e.TMDbID)}
		case kind == "tv" && validNumericID(string(e.TVDbID)):
			ref = ExternalRef{"tvdb", "series", string(e.TVDbID)}
		case strings.HasPrefix(string(e.IMDbID), "tt"):
			ref = ExternalRef{"imdb", "title", string(e.IMDbID)}
		default:
			continue
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ListEntry{Ref: ref, Title: strings.TrimSpace(e.Title), Year: e.Year})
	}
	return out, nil
}

func validNumericID(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0
}
