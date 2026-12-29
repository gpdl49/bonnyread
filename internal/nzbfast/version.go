package nzbfast

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const releasePattern = `(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)`

var (
	releaseVersion = regexp.MustCompile(`^` + releasePattern + `$`)
	qualifiedImage = regexp.MustCompile(`^nzbfast/nzbfast:(` + releasePattern + `)@sha256:[0-9a-f]{64}$`)
)

//go:embed qualification.json
var qualification []byte

var qualifiedVersions = loadQualifiedVersions(qualification)

// Version is the newest qualified NZBFast release.
var Version = qualifiedVersions[0]

func loadQualifiedVersions(data []byte) []string {
	var manifest struct {
		Images []string
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Images) == 0 {
		panic("invalid NZBFast qualification manifest")
	}
	versions := make([]string, 0, len(manifest.Images))
	for _, image := range manifest.Images {
		match := qualifiedImage.FindStringSubmatch(image)
		if match == nil {
			panic("invalid NZBFast qualification image")
		}
		if len(versions) > 0 && compareReleases(versions[len(versions)-1], match[1]) <= 0 {
			panic("NZBFast qualification images must be newest first")
		}
		versions = append(versions, match[1])
	}
	return versions
}

func compareReleases(a, b string) int {
	return version.Compare("go"+a, "go"+b)
}

// CheckVersion rejects versions that cannot be used for downloads.
func (client *Client) CheckVersion(ctx context.Context) error {
	_, err := client.CheckVersionCompatibility(ctx)
	return err
}

// CheckVersionCompatibility also reports a warning for releases newer than the
// qualified range. Settings still need to be verified before a download.
func (client *Client) CheckVersionCompatibility(ctx context.Context) (warning string, err error) {
	var result struct {
		Version string `json:"nzbfast"`
	}
	if err := client.request(ctx, http.MethodGet, url.Values{"mode": {"version"}}, "", nil, &result); err != nil {
		return "", err
	}
	release := strings.TrimPrefix(result.Version, "v")
	if !releaseVersion.MatchString(release) {
		return "", errors.New("unreadable NZBFast version")
	}
	return checkQualifiedVersion(release, qualifiedVersions)
}

func checkQualifiedVersion(release string, qualified []string) (string, error) {
	switch {
	case slices.Contains(qualified, release):
		return "", nil
	case compareReleases(release, qualified[0]) > 0:
		return fmt.Sprintf("NZBFast v%s is newer than the latest qualified release v%s", release, qualified[0]), nil
	default:
		return "", fmt.Errorf("NZBFast v%s is outside the qualified releases (v%s through v%s)", release, qualified[len(qualified)-1], qualified[0])
	}
}
