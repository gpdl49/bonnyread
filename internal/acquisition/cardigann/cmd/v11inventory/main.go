// Command v11inventory inventories template-shaped YAML scalars in a pinned,
// flat definitions directory. See README.md for the provenance contract.
package main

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
	Markers map[string]int
}

type inputCounts struct {
	Strings, Compiled int
}

type report struct {
	SearchInputs         inputCounts
	RejectedYAML         []string `json:",omitempty"`
	Tree                 string
	Files                []fileResult
	Candidates, Compiled int
	// Count distinct affected files, so one repetitive definition cannot dominate.
	FilesByMarker map[string]int
}

func main() {
	dir := flag.String("dir", "", "local flat definitions/v11 directory")
	tree := flag.String("tree", "", "expected 40-hex Git tree ID from the verified commit")
	partial := flag.Bool("report-invalid", false, "emit partial counts for readable YAML and exit unsuccessfully if any document is rejected")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	r, err := inventory(*dir, *tree, *partial)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(r.RejectedYAML) > 0 {
		fmt.Fprintf(os.Stderr, "%d YAML files rejected; inventory incomplete\n", len(r.RejectedYAML))
		os.Exit(1)
	}
}

func objectID(kind string, data []byte) []byte {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d%c", kind, len(data), 0)
	h.Write(data)
	return h.Sum(nil)
}

func inventory(dir, expected string, reportInvalid bool) (report, error) {
	id, err := hex.DecodeString(expected)
	if err != nil || len(id) != sha1.Size {
		return report{}, errors.New("expected a full Git SHA-1 tree ID")
	}
	root, err := os.Open(dir)
	if err != nil {
		return report{}, err
	}
	defer root.Close()
	entries, err := root.ReadDir(maxFiles + 1)
	if err != nil && err != io.EOF {
		return report{}, err
	}
	if len(entries) > maxFiles {
		return report{}, errors.New("tree file limit exceeded")
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var tree bytes.Buffer
	total := 0
	type fixture struct {
		name string
		data []byte
	}
	var fixtures []fixture
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return report{}, err
		}
		if !info.Mode().IsRegular() {
			return report{}, fmt.Errorf("%q: expected regular file", entry.Name())
		}
		if info.Size() > maxFileBytes {
			return report{}, fmt.Errorf("%q: file limit exceeded", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return report{}, err
		}
		total += len(data)
		if total > maxTreeBytes {
			return report{}, errors.New("tree byte limit exceeded")
		}
		mode := "100644"
		if info.Mode()&0100 != 0 {
			mode = "100755"
		}
		fmt.Fprintf(&tree, "%s %s%c", mode, entry.Name(), 0)
		tree.Write(objectID("blob", data))
		switch filepath.Ext(entry.Name()) {
		case ".yml", ".yaml":
			fixtures = append(fixtures, fixture{entry.Name(), data})
		}
	}
	if !bytes.Equal(objectID("tree", tree.Bytes()), id) {
		return report{}, errors.New("directory does not match expected Git tree")
	}
	if len(fixtures) == 0 {
		return report{}, errors.New("verified tree contains no YAML files")
	}
	r := report{Tree: hex.EncodeToString(id), FilesByMarker: map[string]int{}}
	for _, f := range fixtures {
		result, err := scan(f.name, f.data)
		if reportInvalid && errors.Is(err, errDocument) {
			r.RejectedYAML = append(r.RejectedYAML, f.name)
			continue
		}
		if err != nil {
			return report{}, err
		}
		r.Files = append(r.Files, result)
		r.SearchInputs.Strings += result.SearchInputs.Strings
		r.SearchInputs.Compiled += result.SearchInputs.Compiled
		r.Candidates += result.Candidates
		r.Compiled += result.Compiled
		for label := range result.Markers {
			r.FilesByMarker[label]++
		}
	}
	return r, nil
}

var errDocument = errors.New("expected one valid YAML document")

func scan(name string, data []byte) (fileResult, error) {
	r := fileResult{File: name, Failures: map[string]int{}, Markers: map[string]int{}}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || dec.Decode(new(yaml.Node)) != io.EOF {
		return r, fmt.Errorf("%q: %w", name, errDocument)
	}
	r.SearchInputs = searchInputs(doc.Content[0])
	stack := []*yaml.Node{&doc}
	for len(stack) > 0 {
		i := len(stack) - 1
		node := stack[i]
		stack = stack[:i]
		stack = append(stack, node.Content...) // physical nodes only, never expand aliases
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
			continue
		}
		s := node.Value
		if !strings.Contains(s, "{{") && !strings.Contains(s, "}}") {
			continue
		}
		r.Candidates++
		_, err := cardigann.Compile(s)
		switch err {
		case nil:
			r.Compiled++
			continue
		case cardigann.ErrLimit:
			r.Failures["limit"]++
		case cardigann.ErrSyntax:
			r.Failures["syntax"]++
		case cardigann.ErrAction:
			r.Failures["unsupported"]++
		default:
			return r, fmt.Errorf("%q: unexpected compiler error", name)
		}
		for marker := range markers(s) {
			r.Markers[marker]++
		}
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
