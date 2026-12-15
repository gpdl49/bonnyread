// Package acquisition queries release providers and evaluates movie releases.
package acquisition

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	movieparser "github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const maxDocument = 8 << 20

type Movie struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Year        int      `json:"year"`
	ExternalIDs []string `json:"externalIds,omitempty"`
}

type Profile struct {
	Name               string   `json:"name"`
	AllowedResolutions []int    `json:"allowedResolutions"`
	AllowedSources     []string `json:"allowedSources"`
	PreferredCodec     string   `json:"preferredCodec"`
}

type Client struct {
	base *url.URL
	key  string
	http *http.Client
}

func New(origin, key string) (*Client, error) {
	base, err := url.Parse(origin)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || key == "" {
		return nil, errors.New("invalid fixture indexer origin or credential")
	}
	base.Path = "/" + strings.Trim(base.Path, "/")
	return &Client{
		base: base, key: key,
		http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func (client *Client) Metadata(ctx context.Context, metadataID string) (Movie, error) {
	movie, err := client.CatalogMovie(ctx)
	if err != nil {
		return Movie{}, err
	}
	if movie.ID != metadataID {
		return Movie{}, ErrNotFound
	}
	return movie, nil
}

// CatalogMovie returns the single movie exposed by the configured fixture catalog.
func (client *Client) CatalogMovie(ctx context.Context) (Movie, error) {
	data, err := client.get(ctx, client.base.JoinPath("metadata", "movie"))
	if err != nil {
		return Movie{}, err
	}
	var movie Movie
	if err := json.Unmarshal(data, &movie); err != nil || movie.ID == "" || movie.Title == "" || movie.Year < 1880 || movie.Year > 2100 {
		return Movie{}, errors.New("invalid fixture metadata")
	}
	return movie, nil
}

var ErrNotFound = errors.New("fixture metadata ID not found")

func (client *Client) MovieProfile(ctx context.Context) (Profile, error) {
	profileData, err := client.get(ctx, client.base.JoinPath("profiles", "movies"))
	if err != nil {
		return Profile{}, err
	}
	var profile Profile
	if err := json.Unmarshal(profileData, &profile); err != nil || profile.Name == "" || len(profile.AllowedResolutions) == 0 || len(profile.AllowedSources) == 0 {
		return Profile{}, errors.New("invalid fixture release profile")
	}
	return profile, nil
}

func (client *Client) Search(ctx context.Context, movie Movie) ([]model.Release, error) {
	profile, err := client.MovieProfile(ctx)
	if err != nil {
		return nil, err
	}
	path := client.base.JoinPath("api")
	path.RawQuery = url.Values{"t": {"movie"}, "q": {movie.Title}, "year": {strconv.Itoa(movie.Year)}, "apikey": {client.key}}.Encode()
	data, err := client.get(ctx, path)
	if err != nil {
		return nil, err
	}
	var feed struct {
		XMLName xml.Name `xml:"rss"`
		Items   []struct {
			ID        string `xml:"guid"`
			Title     string `xml:"title"`
			Link      string `xml:"link"`
			Enclosure struct {
				URL string `xml:"url,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, errors.New("invalid fixture RSS response")
	}
	releases := make([]model.Release, 0, len(feed.Items))
	ids := make(map[string]bool, len(feed.Items))
	for _, item := range feed.Items {
		if item.ID == "" || item.Title == "" || ids[item.ID] {
			return nil, errors.New("invalid fixture release identity")
		}
		ids[item.ID] = true
		link := item.Enclosure.URL
		if link == "" {
			link = item.Link
		}
		accepted, reasons := evaluate(item.Title, movie, profile)
		nzb, err := client.nzbURL(link)
		if err != nil {
			accepted = false
			reasons = append(reasons, "untrusted_nzb_origin")
		}
		release := model.Release{ID: item.ID, Title: item.Title, Protocol: model.ProtocolUsenet, Accepted: accepted, Reasons: reasons}
		if nzb != nil {
			q := nzb.Query()
			q.Del("apikey")
			nzb.RawQuery = q.Encode()
			release.NZBURL = nzb.String()
		}
		releases = append(releases, release)
	}
	return releases, nil
}

func evaluate(title string, movie Movie, profile Profile) (bool, []string) {
	parsed, err := movieparser.Parse(title)
	switch {
	case err != nil:
		return false, []string{"unparsed_release"}
	case parsed.Attributes.Obfuscated:
		return false, []string{"obfuscated_release"}
	case parsed.Attributes.Extra:
		return false, []string{"sample_or_trailer"}
	case parsed.Attributes.Episodic:
		return false, []string{"episodic_release"}
	case parsed.Title == "" || parsed.Year == 0:
		return false, []string{"unparsed_release"}
	case parsed.Year != movie.Year || normalized(parsed.Title) != normalized(movie.Title):
		return false, []string{"movie_mismatch"}
	}

	quality := parsed.Attributes
	switch {
	case quality.Resolution == 0 || quality.ResolutionInferred:
		return false, []string{"unknown_resolution"}
	case !slices.Contains(profile.AllowedResolutions, quality.Resolution):
		return false, []string{"resolution_not_allowed"}
	case quality.Source == "" || !slices.Contains(profile.AllowedSources, quality.Source):
		return false, []string{"source_not_allowed"}
	}
	reasons := []string{"movie_matched", "profile_quality_allowed"}
	if quality.Codec != "" && quality.Codec == profile.PreferredCodec {
		reasons = append(reasons, "preferred_codec_matched")
	}
	return true, reasons
}

func normalized(name string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == '.' || r == ' ' || r == '_' || r == '-'
	}), " ")
}

func (client *Client) nzbURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || !strings.EqualFold(parsed.Scheme, client.base.Scheme) ||
		!strings.EqualFold(parsed.Host, client.base.Host) || parsed.Fragment != "" ||
		path.Clean(parsed.Path) != parsed.Path ||
		!strings.HasPrefix(parsed.Path, client.base.JoinPath("get").Path+"/") {
		return nil, errors.New("NZB link is outside the fixture endpoint")
	}
	return parsed, nil
}

func (client *Client) Fetch(ctx context.Context, raw string) ([]byte, error) {
	path, err := client.nzbURL(raw)
	if err != nil {
		return nil, err
	}
	query := path.Query()
	query.Set("apikey", client.key)
	path.RawQuery = query.Encode()
	data, err := client.get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := validateNZB(data); err != nil {
		return nil, err
	}
	return data, nil
}

func validateNZB(data []byte) error {
	var nzb struct {
		XMLName xml.Name `xml:"nzb"`
		Files   []struct {
			Segments []string `xml:"segments>segment"`
		} `xml:"file"`
	}
	if err := xml.Unmarshal(data, &nzb); err != nil || len(nzb.Files) == 0 || nzb.XMLName.Space != "http://www.newzbin.com/DTD/2003/nzb" {
		return errors.New("fixture provider returned invalid NZB")
	}
	for _, file := range nzb.Files {
		if len(file.Segments) == 0 {
			return errors.New("fixture NZB has a file without segments")
		}
	}
	return nil
}

func (client *Client) get(ctx context.Context, path *url.URL) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, path.String(), nil)
	if err != nil {
		return nil, errors.New("invalid fixture HTTP request")
	}
	response, err := client.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("fixture provider could not be reached")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fixture provider HTTP status %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxDocument+1))
	if err != nil || len(data) > maxDocument {
		return nil, errors.New("could not read bounded fixture response")
	}
	return data, nil
}
