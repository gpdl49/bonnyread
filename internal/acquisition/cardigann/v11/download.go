package v11

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

const maxTorrentBytes = 8 << 20

// Download fetches a Release's link as the definition's download block says:
// the before request, then an infohash or selectors over the details page. It
// returns the .torrent bytes, or a magnet URI when the result is a magnet
// (ACQ-127, ACQ-128). The bencoded content is not validated here.
func (s *Site) Download(ctx context.Context, link string) ([]byte, string, error) {
	if qbittorrent.Magnet(link) {
		return nil, link, nil
	}
	if err := s.lock(ctx); err != nil {
		return nil, "", err
	}
	defer s.unlock()
	target, err := s.base.Parse(link)
	if err != nil || link == "" || !s.allowed(target) {
		return nil, "", definitionError()
	}
	target.Fragment = ""
	fresh := false
	if s.login != nil && !s.loggedIn {
		if err := s.runLogin(ctx); err != nil {
			return nil, "", err
		}
		fresh = true
	}
	g := &grab{site: s, target: target}
	payload, magnet, err := g.run(ctx)
	if g.loggedOut && err != nil && !fresh {
		if err := s.runLogin(ctx); err != nil {
			return nil, "", err
		}
		g = &grab{site: s, target: target}
		payload, magnet, err = g.run(ctx)
	}
	if g.loggedOut && err != nil {
		var request *acquisition.RequestError
		if errors.As(err, &request) && request.Class == "definition" {
			return nil, "", authError()
		}
	}
	return payload, magnet, err
}

// grab is one attempt at a download. loggedOut records that a response looked
// like the site had ended the session.
type grab struct {
	site      *Site
	target    *url.URL
	values    cardigann.SearchValues
	headers   http.Header
	before    *response
	details   *response
	loggedOut bool
}

func (g *grab) run(ctx context.Context) ([]byte, string, error) {
	s := g.site
	g.values = s.baseValues()
	g.values.DownloadURI = g.target.String()
	headerNode := field(s.download, "headers")
	if headerNode == nil {
		headerNode = s.search.headers
	}
	var err error
	if g.headers, err = renderHeaders(headerNode, g.values); err != nil {
		return nil, "", err
	}
	if before := field(s.download, "before"); before != nil {
		if err := g.runBefore(ctx, before); err != nil {
			return nil, "", err
		}
	}
	if block := field(s.download, "infohash"); block != nil {
		magnet, err := g.infohash(ctx, block)
		return nil, magnet, err
	}
	if selectors := sequence(field(s.download, "selectors")); len(selectors) > 0 {
		return g.selected(ctx, selectors)
	}
	return g.torrent(ctx, g.target)
}

func (g *grab) get(u *url.URL) request {
	return request{method: http.MethodGet, url: u, headers: g.headers}
}

// page parses an HTML response of the site and notes a logged-out state.
func (g *grab) page(resp *response) (*html.Node, error) {
	s := g.site
	if resp.redirect() || resp.status == http.StatusUnauthorized || resp.status == http.StatusForbidden {
		g.loggedOut = s.login != nil
	}
	if err := resp.statusError(); err != nil {
		return nil, err
	}
	page, err := s.loginDocument(resp)
	if err != nil {
		return nil, err
	}
	if s.login != nil && s.login.testSelector != "" {
		present, err := s.selects(page, s.login.testSelector, g.values)
		if err != nil {
			return nil, err
		}
		g.loggedOut = g.loggedOut || !present
	}
	return page, nil
}

// detailsPage is the page at the release's link, or the before response.
func (g *grab) detailsPage(ctx context.Context, useBefore bool) (*html.Node, *url.URL, error) {
	resp := g.before
	if !useBefore || resp == nil {
		if g.details == nil {
			details, err := g.site.fetch(ctx, g.get(g.target), maxBodyBytes)
			if err != nil {
				return nil, nil, err
			}
			g.details = details
		}
		resp = g.details
	}
	page, err := g.page(resp)
	if err != nil {
		return nil, nil, err
	}
	return page, resp.url, nil
}

func (g *grab) runBefore(ctx context.Context, before *yaml.Node) error {
	s := g.site
	var target *url.URL
	if selector := field(before, "pathselector"); selector != nil {
		page, base, err := g.detailsPage(ctx, false)
		if err != nil {
			return err
		}
		path, present, err := s.extractValue(page, selector, g.values)
		if err != nil {
			return err
		}
		if !present {
			return definitionError()
		}
		if target, err = base.Parse(path); err != nil {
			return definitionError()
		}
	} else {
		var err error
		if target, err = s.renderPath(stringValue(field(before, "path")), g.values, s.base); err != nil {
			return err
		}
	}
	inputs, ok := compileInputs(field(before, "inputs"))
	if !ok {
		return definitionError()
	}
	pairs := make([]pair, 0, len(inputs))
	for _, input := range inputs {
		value, err := input.value.Render(g.values)
		if err != nil {
			return definitionError()
		}
		pairs = append(pairs, pair{input.name, value})
	}
	r := g.get(target)
	if strings.EqualFold(stringValue(field(before, "method")), "post") {
		r.method, r.contentType, r.body = http.MethodPost, formContentType, []byte(s.encodePairs(pairs, "&"))
	} else {
		separator := stringValue(field(before, "queryseparator"))
		if separator == "" {
			separator = "&"
		}
		r.url = withQuery(target, s.encodePairs(pairs, separator), separator)
	}
	resp, err := s.fetch(ctx, r, maxBodyBytes)
	if err != nil {
		return err
	}
	g.before = resp
	return resp.statusError()
}

func (g *grab) infohash(ctx context.Context, block *yaml.Node) (string, error) {
	page, _, err := g.detailsPage(ctx, isTrue(field(block, "usebeforeresponse")))
	if err != nil {
		return "", err
	}
	hash, present, err := g.site.extractValue(page, field(block, "hash"), g.values)
	if err != nil {
		return "", err
	}
	hash = strings.TrimSpace(hash)
	if !present || !isInfoHash(hash) {
		return "", definitionError()
	}
	magnet := "magnet:?xt=urn:btih:" + hash
	if titleBlock := field(block, "title"); titleBlock != nil {
		title, present, err := g.site.extractValue(page, titleBlock, g.values)
		if err != nil {
			return "", err
		}
		if present && title != "" {
			magnet += "&dn=" + url.QueryEscape(title)
		}
	}
	return magnet, nil
}

func isInfoHash(s string) bool {
	switch len(s) {
	case 40:
		_, err := hex.DecodeString(s)
		return err == nil
	case 32:
		_, err := base32.StdEncoding.DecodeString(strings.ToUpper(s))
		return err == nil
	}
	return false
}

// selected tries the download selectors in order until one yields a magnet or
// a torrent.
func (g *grab) selected(ctx context.Context, selectors []*yaml.Node) ([]byte, string, error) {
	for _, selector := range selectors {
		page, base, err := g.detailsPage(ctx, isTrue(field(selector, "usebeforeresponse")))
		if err != nil {
			return nil, "", err
		}
		href, present, err := g.site.extractValue(page, selector, g.values)
		if err != nil {
			return nil, "", err
		}
		if !present || href == "" {
			continue
		}
		if qbittorrent.Magnet(href) {
			return nil, href, nil
		}
		target, err := base.Parse(href)
		if err != nil || !g.site.allowed(target) {
			continue
		}
		payload, magnet, err := g.torrent(ctx, target)
		var request *acquisition.RequestError
		if errors.As(err, &request) && request.Class == "definition" {
			continue
		}
		return payload, magnet, err
	}
	return nil, "", definitionError()
}

// torrent fetches the final payload.
func (g *grab) torrent(ctx context.Context, target *url.URL) ([]byte, string, error) {
	s := g.site
	r := g.get(target)
	if strings.EqualFold(stringValue(field(s.download, "method")), "post") {
		r.method, r.contentType, r.body = http.MethodPost, formContentType, []byte{}
	}
	resp, err := s.fetch(ctx, r, maxTorrentBytes)
	if err != nil {
		return nil, "", err
	}
	if resp.redirect() { // only a magnet redirect stays unfollowed
		if location := resp.header.Get("Location"); qbittorrent.Magnet(location) {
			return nil, location, nil
		}
		return nil, "", definitionError()
	}
	if resp.status == http.StatusUnauthorized || resp.status == http.StatusForbidden {
		g.loggedOut = s.login != nil
	}
	if err := resp.statusError(); err != nil {
		return nil, "", err
	}
	data := resp.body
	if len(data) >= 2 && data[0] == 'd' && data[len(data)-1] == 'e' {
		return data, "", nil
	}
	if text := strings.TrimSpace(string(data)); qbittorrent.Magnet(text) {
		return nil, text, nil
	}
	// A login page instead of the file.
	if s.login != nil && (s.isLoginURL(resp.url) || hasPasswordInput(string(data))) {
		g.loggedOut = true
	}
	return nil, "", definitionError()
}
