package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"github.com/dlclark/regexp2"

	"github.com/gpdl49/bonnyread/internal/dotnetregex"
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

type archiveRequest struct {
	Data []byte `json:"data"`
	Name string `json:"name"`
}

type archiveEntry struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
	Dir  bool   `json:"dir"`
}

func (e *hostEnv) openArchive(request []byte) (*zip.Reader, archiveRequest, error) {
	var req archiveRequest
	if !e.caps().Archives {
		return nil, req, notGranted("archive", "capability archives")
	}
	if err := decode(request, &req); err != nil {
		return nil, req, err
	}
	if !bytes.HasPrefix(req.Data, []byte("PK\x03\x04")) && !bytes.HasPrefix(req.Data, []byte("PK\x05\x06")) {
		// RAR and 7z readers are not wired yet (PLT-147); refuse clearly.
		return nil, req, errors.New("unsupported archive format: only zip is supported")
	}
	r, err := zip.NewReader(bytes.NewReader(req.Data), int64(len(req.Data)))
	if err != nil {
		return nil, req, fmt.Errorf("invalid zip: %w", err)
	}
	maxBytes, maxEntries := e.archiveLimits()
	if len(r.File) > maxEntries {
		return nil, req, fmt.Errorf("archive has more than %d entries", maxEntries)
	}
	var total uint64
	for _, f := range r.File {
		total += f.UncompressedSize64
	}
	if total > uint64(maxBytes) {
		return nil, req, fmt.Errorf("archive expands beyond %d bytes", maxBytes)
	}
	return r, req, nil
}

func (e *hostEnv) archiveLimits() (int64, int) {
	maxBytes, maxEntries := e.Archives.MaxBytes, e.Archives.MaxEntries
	if maxBytes <= 0 {
		maxBytes = defaultArchiveMax
	}
	if maxEntries <= 0 {
		maxEntries = defaultArchiveN
	}
	return maxBytes, maxEntries
}

func callArchiveList(_ context.Context, e *hostEnv, request []byte) (any, error) {
	r, _, err := e.openArchive(request)
	if err != nil {
		return nil, err
	}
	entries := make([]archiveEntry, 0, len(r.File))
	for _, f := range r.File {
		entries = append(entries, archiveEntry{Name: f.Name, Size: f.UncompressedSize64, Dir: f.FileInfo().IsDir()})
	}
	return map[string]any{"entries": entries}, nil
}

func callArchiveRead(_ context.Context, e *hostEnv, request []byte) (any, error) {
	r, req, err := e.openArchive(request)
	if err != nil {
		return nil, err
	}
	maxBytes, _ := e.archiveLimits()
	for _, f := range r.File {
		if f.Name != req.Name || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open entry: %w", err)
		}
		// The declared size can lie; bound the actual stream too.
		data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read entry: %w", err)
		}
		if int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("entry expands beyond %d bytes", maxBytes)
		}
		return map[string][]byte{"data": data}, nil
	}
	return nil, fmt.Errorf("entry %q not found", req.Name)
}
