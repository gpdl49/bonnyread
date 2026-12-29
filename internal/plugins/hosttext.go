package plugins

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"github.com/dlclark/regexp2"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

const (
	maxRegexMatches   = 1024
	maxReplaceBytes   = 4 << 20
	maxHTMLBytes      = 8 << 20
	maxSelectNodes    = 1024
	regexCacheSize    = 1024
	defaultArchiveMax = 50 << 20
	defaultArchiveN   = 1000
)

// ArchiveLimits are the admin settings plugins.archive_max_bytes and
// plugins.archive_max_entries (OPN-202). Zero uses 50 MiB and 1,000.
type ArchiveLimits struct {
	MaxBytes   int64
	MaxEntries int
}

// regexCache is the bounded LRU of PLT-138 for plug-in patterns, keyed by
// engine options and the normalised pattern.
var regexCache = struct {
	sync.Mutex
	items map[string]*regexp2.Regexp
	order []string
}{items: map[string]*regexp2.Regexp{}}

func compileRegex(pattern string, ignoreCase bool) (*regexp2.Regexp, error) {
	normalized, err := dotnetregex.Normalize(pattern)
	if err != nil {
		return nil, err
	}
	options := regexp2.None
	if ignoreCase {
		options = regexp2.IgnoreCase
	}
	key := fmt.Sprintf("%d\x00%s", options, normalized)
	regexCache.Lock()
	defer regexCache.Unlock()
	if re, ok := regexCache.items[key]; ok {
		return re, nil
	}
	re, err := regexp2.Compile(normalized, options)
	if err != nil {
		return nil, fmt.Errorf("regex compile failed: %w", err)
	}
	re.MatchTimeout = dotnetregex.MatchTimeout
	if len(regexCache.order) >= regexCacheSize {
		delete(regexCache.items, regexCache.order[0])
		regexCache.order = regexCache.order[1:]
	}
	regexCache.items[key] = re
	regexCache.order = append(regexCache.order, key)
	return re, nil
}

type regexGroup struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Index int    `json:"index"`
	OK    bool   `json:"ok"`
}

type regexMatch struct {
	Index  int          `json:"index"`
	Value  string       `json:"value"`
	Groups []regexGroup `json:"groups"`
}

// callRegexMatch runs a .NET pattern through regexp2 with the platform
// timeout (PLT-133, PLT-134). Indexes are in runes.
func callRegexMatch(ctx context.Context, _ *hostEnv, request []byte) (any, error) {
	var req struct {
		Pattern    string `json:"pattern"`
		Input      string `json:"input"`
		IgnoreCase bool   `json:"ignore_case"`
		All        bool   `json:"all"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	re, err := compileRegex(req.Pattern, req.IgnoreCase)
	if err != nil {
		return nil, err
	}
	var matches []regexMatch
	m, err := re.FindStringMatch(req.Input)
	for err == nil && m != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		match := regexMatch{Index: m.Index, Value: m.String()}
		for _, g := range m.Groups() {
			match.Groups = append(match.Groups, regexGroup{Name: g.Name, Value: g.String(), Index: g.Index, OK: len(g.Captures) > 0})
		}
		matches = append(matches, match)
		if !req.All || len(matches) >= maxRegexMatches {
			break
		}
		m, err = re.FindNextMatch(m)
	}
	if err != nil {
		return nil, dotnetregex.ErrTimeout
	}
	return map[string]any{"matched": len(matches) > 0, "matches": matches}, nil
}

func callRegexReplace(ctx context.Context, _ *hostEnv, request []byte) (any, error) {
	var req struct {
		Pattern     string `json:"pattern"`
		Input       string `json:"input"`
		Replacement string `json:"replacement"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	replacement, err := dotnetregex.CompileReplacement(req.Pattern, req.Replacement)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	out, err := replacement.Replace(req.Input, maxReplaceBytes, deadline)
	if err != nil {
		return nil, err
	}
	return map[string]string{"output": out}, nil
}

type htmlNode struct {
	Text  string            `json:"text"`
	HTML  string            `json:"html"`
	Attrs map[string]string `json:"attrs"`
}

// callHTMLSelect parses a document host-side and returns the nodes matching
// a CSS selector (PLT-147, goquery).
func callHTMLSelect(_ context.Context, _ *hostEnv, request []byte) (any, error) {
	var req struct {
		Doc string `json:"doc"`
		CSS string `json:"css"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if len(req.Doc) > maxHTMLBytes {
		return nil, errors.New("html document exceeds 8 MiB")
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(req.Doc))
	if err != nil {
		return nil, fmt.Errorf("parse html: %w", err)
	}
	matcher, err := cascadia.Compile(req.CSS)
	if err != nil {
		return nil, fmt.Errorf("invalid CSS selector: %w", err)
	}
	selection := doc.FindMatcher(matcher)
	nodes := []htmlNode{}
	selection.EachWithBreak(func(_ int, s *goquery.Selection) bool {
		inner, _ := s.Html()
		node := htmlNode{Text: s.Text(), HTML: inner, Attrs: map[string]string{}}
		for _, attr := range s.Nodes[0].Attr {
			node.Attrs[attr.Key] = attr.Val
		}
		nodes = append(nodes, node)
		return len(nodes) < maxSelectNodes
	})
	return map[string]any{"nodes": nodes}, nil
}

// callParseRelease runs the core release parser (D20).
func callParseRelease(_ context.Context, _ *hostEnv, request []byte) (any, error) {
	var req struct {
		Title string `json:"title"`
		Kind  string `json:"kind"`
	}
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	switch req.Kind {
	case "tv", "":
		release, err := tv.Parse(req.Title)
		if err != nil {
			return nil, err
		}
		return release, nil
	case "movie":
		release, err := movie.Parse(req.Title)
		if err != nil {
			return nil, err
		}
		return release, nil
	}
	return nil, errors.New("kind must be tv or movie")
}
