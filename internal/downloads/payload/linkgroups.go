package payload

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type LinkGroup = model.LinkGroup
type Coverage = model.Coverage

func validateCoverage(c Coverage) error {
	if c.Whole() {
		return nil
	}
	if strings.TrimSpace(c.Key) == "" || c.First < 0 || c.Last < c.First {
		return invalid(KindLinkGroups, "invalid coverage")
	}
	return nil
}

type Link = model.Link

func validateLinkGroup(g LinkGroup) error {
	if err := validateCoverage(g.Coverage); err != nil {
		return err
	}
	if g.Size < 0 || len(g.Links) == 0 {
		return invalid(KindLinkGroups, "group needs links and a non-negative size")
	}
	for i, link := range g.Links {
		if err := validateLink(link); err != nil {
			return fmt.Errorf("link %d: %w", i, err)
		}
	}
	return nil
}

func validateLink(l Link) error {
	if !validHost(l.Host) {
		return invalid(KindLinkGroups, "invalid host name")
	}
	if !validHTTPURL(l.URL.Reveal()) {
		return invalid(KindLinkGroups, "link URL must be HTTP or HTTPS without user info")
	}
	return nil
}

// validHost accepts lower-case host driver names: letters, digits, '.', '-'.
func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	return !containsFunc(host, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-'
	})
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && !strings.ContainsAny(raw, "\x00\r\n\t ")
}

func marshalSummary(p Payload) ([]byte, error) { return json.Marshal(summarise(p)) }
