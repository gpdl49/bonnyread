// Package v11 is the Cardigann v11 engine: definition inventory, validation,
// request rendering and release extraction. The offline inventory command
// (cmd/v11inventory, see its README.md for the provenance contract) and the
// runtime cardigann driver (runtime.go) share it.
package v11

import (
	"bytes"
	"crypto/sha1" // Git SHA-1 object IDs for interoperability with the pinned source.
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"gopkg.in/yaml.v3"
)

const (
	maxFiles     = 2048
	maxFileBytes = 1 << 20
	maxTreeBytes = 64 << 20
)

type fileResult struct {
	SearchInputs         inputCounts
	File                 string
	Candidates, Compiled int
	Failures             map[string]int
	// Labels count rejected scalars containing each marker, once per scalar.
	Markers     map[string]int
	Render      *renderResult      `json:",omitempty"`
	Fixtures    *fixtureResult     `json:",omitempty"`
	Validation  *validationResult  `json:",omitempty"`
	FilterRegex *filterRegexCounts `json:",omitempty"`
	Blockers    *blockerResult     `json:",omitempty"`
}

type inputCounts struct {
	Strings, Compiled int
}

type report struct {
	SearchInputs         inputCounts
	RejectedYAML         []string           `json:",omitempty"`
	YAMLFailures         []yamlFailure      `json:",omitempty"`
	SchemaVersion        int                `json:",omitempty"`
	FilterRegex          *filterRegexCounts `json:",omitempty"`
	Recorded             *recordedSummary   `json:",omitempty"`
	Blockers             *blockerSummary    `json:",omitempty"`
	Tree                 string
	Files                []fileResult
	Candidates, Compiled int
	// Count distinct affected files, so one repetitive definition cannot dominate.
	FilesByMarker map[string]int
}

type yamlFailure struct {
	File         string
	Kind         string
	Line, Column int `json:",omitempty"`
}

// Main runs the inventory command with args (without the program name) and
// returns its exit status.
func Main(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("v11inventory", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "local flat definitions/v11 directory")
	tree := flags.String("tree", "", "expected 40-hex Git tree ID from the verified commit")
	partial := flags.Bool("report-invalid", false, "emit partial counts for readable YAML and exit unsuccessfully if any document is rejected")
	validate := flags.Bool("validate", false, "validate v11 schema and standalone filter regexes from the verified tree")
	render := flags.Bool("render", false, "execute brace candidates with synthetic empty and populated contexts")
	fixtures := flags.String("fixtures", "", "local golden manifest for a verified tree (implies -render)")
	recorded := flags.String("recorded", "", "local directory of per-definition recorded response fixtures (implies -render)")
	recordedTree := flags.String("recorded-tree", "", "expected 40-hex Git tree ID of the -recorded directory")
	blockers := flags.Bool("blockers", false, "inventory static blockers for recorded extraction in each definition")
	if flags.Parse(args) != nil {
		return 2
	}
	if *dir == "" || flags.NArg() != 0 || (*fixtures != "" && *recorded != "") || (*recorded == "") != (*recordedTree == "") {
		flags.Usage()
		return 2
	}
	var options scanOptions
	options.validate = *validate
	options.blockers = *blockers
	options.render = *render || *fixtures != "" || *recorded != ""
	if *recorded != "" {
		var err error
		options.recorded, err = loadRecorded(*recorded, *recordedTree)
		if err != nil {
			fmt.Fprintln(stderr, "recorded fixtures:", err)
			return 1
		}
	}
	if *fixtures != "" {
		var err error
		options.fixtures, err = loadCases(*fixtures)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	r, err := inventoryWithOptions(*dir, *tree, *partial || options.render || options.validate || options.blockers, options)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if n := r.failedFiles(); n > 0 {
		fmt.Fprintf(stderr, "%d definitions failed\n", n)
		return 1
	}
	if r.Recorded != nil && r.Recorded.UnknownFixtures > 0 {
		fmt.Fprintf(stderr, "%d recorded fixtures name no definition\n", r.Recorded.UnknownFixtures)
		return 1
	}
	return 0
}

func objectID(kind string, data []byte) []byte {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d%c", kind, len(data), 0)
	h.Write(data)
	return h.Sum(nil)
}

func inventory(dir, expected string, reportInvalid bool) (report, error) {
	return inventoryWithOptions(dir, expected, reportInvalid, scanOptions{})
}

type scanOptions struct {
	validate bool
	schema   *definitionSchema
	render   bool
	fixtures *goldenManifest
	recorded *recordedSet
	blockers bool
}

type treeFile struct {
	name string
	data []byte
}

type treeLimits struct {
	files, fileBytes, treeBytes int
}

var definitionLimits = treeLimits{maxFiles, maxFileBytes, maxTreeBytes}

// readVerifiedTree reads every regular file of a flat directory in Git name
// order and checks the directory against the expected Git tree object ID.
func readVerifiedTree(dir, expected string, limits treeLimits) ([]treeFile, []byte, error) {
	id, err := hex.DecodeString(expected)
	if err != nil || len(id) != sha1.Size {
		return nil, nil, errors.New("expected a full Git SHA-1 tree ID")
	}
	root, err := os.Open(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	entries, err := root.ReadDir(limits.files + 1)
	if err != nil && err != io.EOF {
		return nil, nil, err
	}
	if len(entries) > limits.files {
		return nil, nil, errors.New("tree file limit exceeded")
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var tree bytes.Buffer
	total := 0
	files := make([]treeFile, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("%q: expected regular file", entry.Name())
		}
		if info.Size() > int64(limits.fileBytes) {
			return nil, nil, fmt.Errorf("%q: file limit exceeded", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, nil, err
		}
		if len(data) > limits.fileBytes {
			return nil, nil, fmt.Errorf("%q: file limit exceeded", entry.Name())
		}
		total += len(data)
		if total > limits.treeBytes {
			return nil, nil, errors.New("tree byte limit exceeded")
		}
		mode := "100644"
		if info.Mode()&0100 != 0 {
			mode = "100755"
		}
		fmt.Fprintf(&tree, "%s %s%c", mode, entry.Name(), 0)
		tree.Write(objectID("blob", data))
		files = append(files, treeFile{entry.Name(), data})
	}
	if !bytes.Equal(objectID("tree", tree.Bytes()), id) {
		return nil, nil, errors.New("directory does not match expected Git tree")
	}
	return files, id, nil
}

func inventoryWithOptions(dir, expected string, reportInvalid bool, options scanOptions) (report, error) {
	files, id, err := readVerifiedTree(dir, expected, definitionLimits)
	if err != nil {
		return report{}, err
	}
	var fixtures []treeFile
	var schemaData []byte
	for _, f := range files {
		if options.validate && f.name == "schema.json" {
			schemaData = f.data
		}
		switch filepath.Ext(f.name) {
		case ".yml", ".yaml":
			fixtures = append(fixtures, f)
		}
	}
	if len(fixtures) == 0 {
		return report{}, errors.New("verified tree contains no YAML files")
	}
	r := report{Tree: hex.EncodeToString(id), FilesByMarker: map[string]int{}}
	if options.blockers {
		r.Blockers = newBlockerSummary()
	}
	if options.validate {
		options.schema, err = compileDefinitionSchema(schemaData)
		if err != nil {
			return report{}, err
		}
		r.SchemaVersion = 11
		r.FilterRegex = &filterRegexCounts{}
	}
	if options.fixtures != nil {
		if options.fixtures.Tree != r.Tree {
			return report{}, errors.New("golden manifest tree does not match verified Git tree")
		}
		for name := range options.fixtures.Definitions {
			if !slices.ContainsFunc(fixtures, func(f treeFile) bool { return f.name == name }) {
				return report{}, errors.New("golden manifest names an unknown definition")
			}
		}
	}
	if options.recorded != nil {
		if options.fixtures != nil {
			return report{}, errors.New("golden manifest and recorded fixtures are mutually exclusive")
		}
		options.render = true
		options.recorded.bind(r.Tree, fixtures)
	}
	for _, f := range fixtures {
		result, err := scanWithOptions(f.name, f.data, options)
		if reportInvalid && errors.Is(err, errDocument) {
			r.RejectedYAML = append(r.RejectedYAML, f.name)
			if options.validate {
				failure := yamlFailure{File: f.name, Kind: "invalid-document"}
				var detail *yamlProjectionError
				if errors.As(err, &detail) {
					failure.Kind, failure.Line, failure.Column = detail.Kind, detail.Line, detail.Column
				}
				r.YAMLFailures = append(r.YAMLFailures, failure)
			}
			continue
		}
		if err != nil {
			return report{}, err
		}
		r.Files = append(r.Files, result)
		if r.Blockers != nil {
			r.Blockers.add(result.Blockers)
		}
		if r.FilterRegex != nil {
			r.FilterRegex.Regexp += result.FilterRegex.Regexp
			r.FilterRegex.ReReplace += result.FilterRegex.ReReplace
			r.FilterRegex.Compiled += result.FilterRegex.Compiled
			r.FilterRegex.Probed += result.FilterRegex.Probed
		}
		r.SearchInputs.Strings += result.SearchInputs.Strings
		r.SearchInputs.Compiled += result.SearchInputs.Compiled
		r.Candidates += result.Candidates
		r.Compiled += result.Compiled
		for label := range result.Markers {
			r.FilesByMarker[label]++
		}
	}
	if options.recorded != nil {
		summarizeRecorded(&r, options.recorded, len(fixtures))
	}
	if r.Blockers != nil {
		r.Blockers.Rejected = len(r.RejectedYAML)
	}
	return r, nil
}

var errDocument = errors.New("expected one valid YAML document")

func scan(name string, data []byte) (fileResult, error) {
	return scanWithOptions(name, data, scanOptions{})
}

func scanWithOptions(name string, data []byte, options scanOptions) (fileResult, error) {
	r := fileResult{File: name, Failures: map[string]int{}, Markers: map[string]int{}}
	if options.render {
		r.Render = &renderResult{}
	}
	doc, ok := decodeDocument(data)
	if !ok {
		return r, fmt.Errorf("%q: %w", name, errDocument)
	}
	root := doc.Content[0]
	if options.schema != nil {
		var err error
		r.Validation, err = options.schema.validate(root)
		if err != nil {
			return r, fmt.Errorf("%q: %w", name, err)
		}
		counts := checkFilterRegexes(root, r.Validation)
		r.FilterRegex = &counts
	}
	r.SearchInputs = searchInputs(root)
	if options.fixtures != nil {
		r.Fixtures = runCases(root, options.fixtures.Definitions[name])
	}
	var recordedCases []goldenCase
	var templates []recordedTemplate
	var compileFailures []templateFailure
	if options.recorded != nil {
		r.Fixtures, recordedCases = runRecorded(root, name, data, options.recorded)
	}
	stack := []*yaml.Node{doc}
	for len(stack) > 0 {
		i := len(stack) - 1
		node := stack[i]
		stack = stack[:i]
		// Visit physical nodes in source order without expanding aliases.
		for j := len(node.Content) - 1; j >= 0; j-- {
			stack = append(stack, node.Content[j])
		}
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
			continue
		}
		s := node.Value
		if !strings.Contains(s, "{{") && !strings.Contains(s, "}}") {
			continue
		}
		r.Candidates++
		tmpl, err := cardigann.Compile(s)
		if err == nil {
			r.Compiled++
			if options.render {
				r.Render.check(node, tmpl)
			}
			if recordedCases != nil {
				templates = append(templates, recordedTemplate{node.Line, node.Column, tmpl})
			}
			continue
		}
		kind := templateError(err)
		if kind == "unexpected" {
			return r, fmt.Errorf("%q: unexpected compiler error", name)
		}
		r.Failures[kind]++
		compileFailures = append(compileFailures, templateFailure{node.Line, node.Column, "compile", kind})
		if options.render {
			r.Render.Failures = append(r.Render.Failures, templateFailure{node.Line, node.Column, "compile", kind})
		}
		for marker := range markers(s) {
			r.Markers[marker]++
		}
	}
	if recordedCases != nil {
		r.Fixtures.Render = renderRecorded(templates, recordedCases)
	}
	if options.blockers {
		r.Blockers = definitionBlockers(root, compileFailures)
	}
	return r, nil
}

// Markers describe co-occurrence on rejected scalars, not causality. Only
// report fixed labels; never include source expressions or setting names.
func markers(source string) map[string]bool {
	found := map[string]bool{}
	for {
		_, rest, ok := strings.Cut(source, "{{")
		if !ok {
			break
		}
		body, tail, closed := strings.Cut(rest, "}}")
		if !closed {
			break
		}
		source = tail
		tokens := strings.Fields(body)
		if len(tokens) == 0 {
			continue
		}
		head := tokens[0]
		if head == "if" && len(tokens) > 1 {
			head = tokens[1]
		}
		switch head {
		case "and", "or", "eq", "ne", "range", "re_replace", "join":
			found[head] = true
		}
		for _, token := range tokens {
			switch {
			case strings.HasPrefix(token, ".Config."):
				found[".Config"] = true
			case strings.HasPrefix(token, ".Result."):
				found[".Result"] = true
			case token == ".True" || token == ".False":
				found["boolean constants"] = true
			case token == ".Today.Year":
				found[".Today.Year"] = true
			}
		}
	}
	if len(found) == 0 {
		found["unclassified"] = true
	}
	return found
}

// Inspect physical string values in Search.inputs and SearchPathBlock.inputs.
// Keys, alias references and non-string values are outside this denominator.
func searchInputs(root *yaml.Node) inputCounts {
	var counts inputCounts
	count := func(inputs *yaml.Node) {
		if inputs == nil || inputs.Kind != yaml.MappingNode {
			return
		}
		for i := 1; i < len(inputs.Content); i += 2 {
			v := inputs.Content[i]
			if v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" {
				counts.Strings++
				if _, err := cardigann.Compile(v.Value); err == nil {
					counts.Compiled++
				}
			}
		}
	}
	search := field(root, "search")
	count(field(search, "inputs"))
	if paths := field(search, "paths"); paths != nil && paths.Kind == yaml.SequenceNode {
		for _, path := range paths.Content {
			count(field(path, "inputs"))
		}
	}
	return counts
}

func field(node *yaml.Node, name string) *yaml.Node {
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind == yaml.ScalarNode && key.ShortTag() == "!!str" && key.Value == name {
				return node.Content[i+1]
			}
		}
	}
	return nil
}
