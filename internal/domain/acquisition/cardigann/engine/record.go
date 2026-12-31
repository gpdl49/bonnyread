package engine

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"go.yaml.in/yaml/v4"
	"golang.org/x/net/html"
)

// The recorder captures one public search response per query for a
// definition of a verified tree and writes it as a recorded fixture
// (<definition>.json) for the -recorded lane. It is a maintainer tool: it is
// the only part of this package that talks to a site, it never logs in and it
// never sends credentials, so it can only record definitions that search
// without an account. Expected values are a snapshot of the current offline
// extractor and must be reviewed before they are committed.

// recordUserAgent identifies the recorder without naming any person.
const recordUserAgent = "bonnyread-cardigann-recorder/1 (+offline test fixtures)"

type queryList []string

func (q *queryList) String() string     { return strings.Join(*q, ",") }
func (q *queryList) Set(v string) error { *q = append(*q, v); return nil }

// RecordMain runs the cardigannrecord command.
func RecordMain() {
	dir := flag.String("dir", "", "local flat definitions/v11 directory")
	tree := flag.String("tree", "", "expected 40-hex Git tree ID of -dir")
	out := flag.String("out", "", "recorded fixture directory to write <definition>.json into")
	name := flag.String("definition", "", "definition filename, such as linuxtracker.yml")
	kind := flag.String("t", "search", "query type: search, tvsearch or movie")
	base := flag.String("base", "", "site base URL (default: the definition's first link)")
	bodyPath := flag.String("body", "", "offline response body to use for a synthetic fixture")
	maxPaths := flag.Int("paths", 1, "maximum search paths to record per query")
	var queries queryList
	flag.Var(&queries, "q", "search keywords; repeat for several cases")
	flag.Parse()
	if *dir == "" || *tree == "" || *out == "" || *name == "" || len(queries) == 0 || *maxPaths < 1 || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	transport := http.DefaultTransport
	now := time.Now().UTC().Truncate(time.Second)
	if *bodyPath != "" {
		body, err := os.ReadFile(*bodyPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "read fixture:", err)
			os.Exit(1)
		}
		transport = fixtureTransport(body)
		now = suiteNow
	}
	fixture, err := record(ctx, transport, *dir, *tree, *name, *kind, *base, queries, *maxPaths, now)
	if err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
		os.Exit(1)
	}
	if err := writeJSON(filepath.Join(*out, *name+".json"), fixture); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for i, c := range fixture.Cases {
		fmt.Fprintf(os.Stderr, "case %d: path %d, %d Releases\n", i+1, c.PathIndex, len(c.WantReleases))
	}
}

type fixtureTransport []byte

func (body fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Request: req, Header: make(http.Header),
		Body: io.NopCloser(bytes.NewReader(body)),
	}, nil
}

func record(ctx context.Context, transport http.RoundTripper, dir, tree, name, kind, baseURL string, queries []string,
	maxPaths int, now time.Time) (*recordedFixture, error) {
	files, id, err := readVerifiedTree(dir, tree, definitionLimits)
	if err != nil {
		return nil, err
	}
	var data []byte
	for _, f := range files {
		if f.name == name {
			data = f.data
		}
	}
	if data == nil {
		return nil, errors.New("definition not in verified tree")
	}
	def, err := Parse(name, data)
	if err != nil {
		return nil, err
	}
	if def.login != nil {
		return nil, errors.New("definition has a login block; the recorder records public searches only")
	}
	if baseURL == "" {
		if len(def.Links) == 0 {
			return nil, errors.New("definition has no HTTP link; pass -base")
		}
		baseURL = def.Links[0]
	}
	base, err := url.Parse(baseURL)
	if err != nil || !isHTTP(base) {
		return nil, errors.New("base URL must be absolute HTTP(S)")
	}
	fixture := &recordedFixture{Tree: hex.EncodeToString(id), Definition: name, Blob: hex.EncodeToString(objectID("blob", data))}
	client := &http.Client{Transport: transport, Timeout: 45 * time.Second}
	for _, keywords := range queries {
		requests, err := def.SearchRequests(base, url.Values{"t": {kind}, "q": {keywords}}, def.Config(base, nil), now)
		if err != nil {
			return nil, err
		}
		if len(requests) > maxPaths {
			requests = requests[:maxPaths]
		}
		for _, req := range requests {
			c, err := recordCase(ctx, client, def, req, now)
			if err != nil {
				return nil, fmt.Errorf("path %d: %w", req.Path, err)
			}
			fixture.Cases = append(fixture.Cases, c)
			if def.requestDelay > 0 {
				time.Sleep(def.requestDelay)
			}
		}
	}
	if len(fixture.Cases) > maxRecordedCases {
		return nil, errors.New("too many cases")
	}
	return fixture, nil
}

func recordCase(ctx context.Context, client *http.Client, def *Definition, req SearchRequest, now time.Time) (goldenCase, error) {
	var body io.Reader
	if req.Form != nil {
		body = strings.NewReader(req.Form.Encode())
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL.String(), body)
	if err != nil {
		return goldenCase{}, err
	}
	for k, v := range req.Header {
		httpReq.Header.Set(k, v)
	}
	if httpReq.Header.Get("User-Agent") == "" {
		httpReq.Header.Set("User-Agent", recordUserAgent)
	}
	if req.Form != nil {
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	follow := req.follow
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if !follow || len(via) >= 5 {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return goldenCase{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return goldenCase{}, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	raw, err := readLimited(resp.Body, maxFileBytes)
	if err != nil {
		return goldenCase{}, err
	}
	responseURL := *resp.Request.URL
	responseURL.User = nil
	responseURL.Fragment = ""
	c := goldenCase{PathIndex: req.Path, Values: req.values, ResponseURL: responseURL.String(), Now: &now,
		categories: def.siteCategories, categoryDescs: def.categoryDescs, publicMagnets: def.public}
	c.Body, err = recordBody(def, req.format, raw)
	if err != nil {
		return goldenCase{}, err
	}
	if err := snapshotCase(def.root, &c); err != nil {
		return goldenCase{}, err
	}
	if len(c.WantReleases) == 0 {
		fmt.Fprintf(os.Stderr, "warning: path %d recorded zero Releases; check the response before committing\n", req.Path)
	}
	return c, nil
}

// recordBody decodes the site encoding as Definition.Releases does and
// scrubs the page: scripts, styles, frames, comments, hidden form values and
// meta tokens are removed, because they can carry session or tracking
// identifiers and are never read by extraction. In JSON bodies, string values
// under keys that name a person (uploader, username and the like) are
// replaced with "redacted". Expected Releases are computed after scrubbing.
func recordBody(def *Definition, format string, raw []byte) (json.RawMessage, error) {
	switch format {
	case "json":
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var doc any
		if err := dec.Decode(&doc); err != nil {
			return nil, errors.New("response is not JSON")
		}
		return json.Marshal(redactJSON(doc))
	case "xml":
		raw = def.decodeXML(raw)
	default:
		scrubbed, err := scrubHTML(def.decode(raw))
		if err != nil {
			return nil, err
		}
		raw = scrubbed
	}
	return json.Marshal(string(raw))
}

// personKeys are JSON keys, compared case-insensitively, whose string values
// identify a person rather than a release.
var personKeys = map[string]bool{"username": true, "user": true, "user_name": true, "uploader": true,
	"uploader_name": true, "owner": true, "author": true, "email": true, "submitter": true, "nick": true}

func redactJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if _, ok := child.(string); ok && personKeys[strings.ToLower(k)] && child != "" {
				t[k] = "redacted"
			} else {
				t[k] = redactJSON(child)
			}
		}
	case []any:
		for i := range t {
			t[i] = redactJSON(t[i])
		}
	}
	return v
}

func scrubHTML(page []byte) ([]byte, error) {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil, err
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for child := n.FirstChild; child != nil; {
			next := child.NextSibling
			drop := child.Type == html.CommentNode
			if child.Type == html.ElementNode {
				switch child.Data {
				case "script", "style", "noscript", "iframe", "svg":
					drop = true
				case "input":
					if strings.EqualFold(attr(child, "type"), "hidden") {
						setAttr(child, "value", "")
					}
				case "meta":
					if attr(child, "content") != "" && attr(child, "name") != "" &&
						!strings.EqualFold(attr(child, "name"), "description") {
						setAttr(child, "content", "")
					}
				}
			}
			if drop {
				n.RemoveChild(child)
			} else {
				walk(child)
			}
			child = next
		}
	}
	walk(doc)
	var buf bytes.Buffer
	if err := html.Render(&buf, doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, value string) {
	for i, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			n.Attr[i].Val = value
		}
	}
}

// snapshotCase fills the expected path, inputs and Releases from the current
// extractor, then checks that the case passes as the -recorded lane runs it.
func snapshotCase(root *yaml.Node, c *goldenCase) error {
	kind := runCase(root, *c, func(path string) string {
		c.WantPath = &path
		return ""
	}, func(inputs map[string]string) string {
		c.WantInputs = inputs
		return ""
	}, func(releases []acquisition.Release) string {
		if releases == nil {
			releases = []acquisition.Release{}
		}
		c.WantReleases = releases
		return ""
	})
	if kind != "" {
		return fmt.Errorf("extraction failed: %s", kind)
	}
	// Round-trip through JSON, as the committed fixture will be read.
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var back goldenCase
	if err := json.Unmarshal(data, &back); err != nil {
		return err
	}
	back.categories, back.categoryDescs, back.publicMagnets = c.categories, c.categoryDescs, c.publicMagnets
	if kind := checkCase(root, back); kind != "" {
		return fmt.Errorf("snapshot does not replay: %s", kind)
	}
	if !reflect.DeepEqual(back.WantReleases, c.WantReleases) {
		return errors.New("snapshot Releases change in JSON")
	}
	return nil
}
