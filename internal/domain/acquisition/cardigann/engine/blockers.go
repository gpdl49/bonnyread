package engine

import (
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The blocker inventory runs the recorded extractor's compile steps over a
// definition without any response body. Each blocker is a construct that
// makes every recorded case of the definition fail with a fixed code, no
// matter which response is supplied. Reports carry fixed codes, fixed detail
// labels and source coordinates, never definition text.

const maxBlockerDetails = 32

type blockerResult struct {
	// Ready is true when no static blocker remains, so a recorded fixture
	// could pass. It does not prove that one will.
	Ready                  bool
	Paths, HTML, JSON, XML int
	Count                  int
	Blockers               []blocker `json:",omitempty"`
	blockingKinds          []string
	blockingKindDetail     []string
}

type blocker struct {
	Line, Column int
	Kind         string
	Detail       string `json:",omitempty"`
}

type blockerSummary struct {
	Definitions, Ready int
	// Rejected definitions failed YAML decoding and are not otherwise counted.
	Rejected int
	// DefinitionsByKind counts distinct definitions with at least one blocker
	// of each kind, and DefinitionsByDetail the same for kind:detail labels.
	DefinitionsByKind   map[string]int
	DefinitionsByDetail map[string]int
	// SoleKind counts definitions whose blockers all share one kind, so that
	// removing the kind would leave them Ready; SoleDetail the same for
	// kind:detail labels.
	SoleKind   map[string]int
	SoleDetail map[string]int
}

func newBlockerSummary() *blockerSummary {
	return &blockerSummary{
		DefinitionsByKind: map[string]int{}, DefinitionsByDetail: map[string]int{},
		SoleKind: map[string]int{}, SoleDetail: map[string]int{},
	}
}

func (s *blockerSummary) add(r *blockerResult) {
	s.Definitions++
	if r.Ready {
		s.Ready++
		return
	}
	for _, k := range r.blockingKinds {
		s.DefinitionsByKind[k]++
	}
	for _, k := range r.blockingKindDetail {
		s.DefinitionsByDetail[k]++
	}
	if len(r.blockingKinds) == 1 {
		s.SoleKind[r.blockingKinds[0]]++
	}
	if len(r.blockingKindDetail) == 1 {
		s.SoleDetail[r.blockingKindDetail[0]]++
	}
}

type blockerScan struct {
	result *blockerResult
	all    []blocker
}

func (b *blockerScan) add(node *yaml.Node, kind, detail string) {
	var line, column int
	if node != nil {
		line, column = node.Line, node.Column
	}
	b.all = append(b.all, blocker{line, column, kind, detail})
}

// definitionBlockers inventories the static blockers of one decoded
// definition. templateFailures holds the source coordinates of brace
// candidates that did not compile, which also fail recorded mode.
func definitionBlockers(root *yaml.Node, templateFailures []templateFailure) *blockerResult {
	b := &blockerScan{result: &blockerResult{}}
	for _, f := range templateFailures {
		b.all = append(b.all, blocker{f.Line, f.Column, "template-compile", f.Kind})
	}
	search := field(root, "search")
	paths := field(search, "paths")
	if paths == nil || paths.Kind != yaml.SequenceNode || len(paths.Content) == 0 {
		b.add(search, "search-path", "")
	} else {
		b.searchPaths(search, paths)
	}
	if node := field(search, "preprocessingfilters"); node != nil {
		b.add(node, "unsupported-preprocessing", "")
	}
	fields := field(search, "fields")
	if fields == nil || fields.Kind != yaml.MappingNode {
		b.add(search, "unsupported-fields", "")
	} else {
		for _, format := range b.formats() {
			b.fields(fields, format)
		}
	}
	return b.finish()
}

func (b *blockerScan) searchPaths(search, paths *yaml.Node) {
	b.result.Paths = len(paths.Content)
	b.inputs(field(search, "inputs"))
	for _, path := range paths.Content {
		switch responseFormat(path) {
		case "html":
			b.result.HTML++
		case "json":
			b.result.JSON++
		case "xml":
			b.result.XML++
		default:
			b.add(field(path, "response"), "unsupported-response", "other")
		}
		if !isString(field(path, "path")) {
			b.add(path, "search-path", "")
		}
		b.inputs(field(path, "inputs"))
	}
	rows := field(search, "rows")
	for _, format := range b.formats() {
		compiled, kind := compileRows(rows, format)
		selector := field(rows, "selector")
		if kind != "" {
			switch {
			case kind == "unsupported-selector" && isString(selector):
				b.add(selector, kind, selectorLabel(selector.Value))
			case kind == "unsupported-rows" && format == "json" && isString(selector):
				if _, code := compileJSONSelection(selector.Value, false); code != "" {
					b.add(selector, kind, jsonSelectorLabel(selector.Value))
				} else {
					b.add(rows, kind, rowsDetail(rows, kind))
				}
			default:
				b.add(rows, kind, rowsDetail(rows, kind))
			}
		} else if format == "json" && !rowsSelectorSupported(selector.Value, compiled.json) {
			b.add(selector, "unsupported-rows", jsonSelectorLabel(selector.Value))
		}
	}
}

// formats lists the response formats the definition's search paths use.
func (b *blockerScan) formats() []string {
	var out []string
	if b.result.HTML > 0 {
		out = append(out, "html")
	}
	if b.result.JSON > 0 {
		out = append(out, "json")
	}
	if b.result.XML > 0 {
		out = append(out, "xml")
	}
	return out
}

// inputs applies the static checks of renderInputs to every input.
func (b *blockerScan) inputs(inputs *yaml.Node) {
	if inputs == nil {
		return
	}
	if inputs.Kind != yaml.MappingNode {
		b.add(inputs, "unsupported-input", "shape")
		return
	}
	seen := map[string]bool{}
	for i := 0; i < len(inputs.Content); i += 2 {
		key, value := inputs.Content[i], inputs.Content[i+1]
		switch {
		case !isString(key) || seen[key.Value]:
			b.add(key, "unsupported-input", "key")
		case strings.Contains(key.Value, "{{"):
			b.add(key, "unsupported-input", "templated-key")
		case !inputScalar(value):
			b.add(value, "unsupported-input", inputValueLabel(value))
		}
		seen[key.Value] = true
	}
}

func inputValueLabel(value *yaml.Node) string {
	if value.Kind != yaml.ScalarNode {
		return "non-scalar"
	}
	switch value.ShortTag() {
	case "!!int", "!!float":
		return "number"
	case "!!bool":
		return "boolean"
	case "!!null":
		return "null"
	}
	return "non-string"
}

func rowsDetail(rows *yaml.Node, kind string) string {
	if kind == "unsupported-row-filter" {
		for _, filter := range field(rows, "filters").Content {
			if name := stringValue(field(filter, "name")); name != andmatchFilter && name != "strdump" {
				return filterLabel(name)
			}
		}
	}
	if kind == "unsupported-rows" && rows != nil && !isString(field(rows, "selector")) {
		return "selector"
	}
	return ""
}

func (b *blockerScan) fields(fields *yaml.Node, format string) {
	seen := map[string]bool{}
	for i := 0; i < len(fields.Content); i += 2 {
		key, value := fields.Content[i], fields.Content[i+1]
		if !isString(key) || seen[key.Value] {
			b.add(key, "unsupported-fields", "")
			continue
		}
		seen[key.Value] = true
		switch kind := fieldNameKind(key.Value); kind {
		case "unsupported-field-modifier":
			_, modifier, _ := strings.Cut(key.Value, "|")
			b.add(key, kind, fieldModifierLabel(modifier))
			continue
		case "unsupported-fields":
			b.add(key, kind, fieldNameLabel(key.Value))
			continue
		}
		// Template compile failures are reported once, as template-compile.
		if _, _, kind := compileField(key.Value, value, format, maxReleaseFilters); kind != "" && !strings.HasPrefix(kind, "field-") {
			node, detail := fieldDetail(value, kind, format != "json")
			b.add(node, kind, detail)
		}
	}
}

// fieldDetail locates the construct behind a field compile failure.
func fieldDetail(value *yaml.Node, kind string, isHTML bool) (*yaml.Node, string) {
	switch kind {
	case "unsupported-filter", "unsupported-date-layout":
		filters := field(value, "filters")
		if filters == nil || filters.Kind != yaml.SequenceNode {
			return value, "shape"
		}
		for _, filter := range filters.Content {
			if _, k := compileReleaseFilters(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{filter}}, maxReleaseFilters); k == kind {
				name := stringValue(field(filter, "name"))
				label := filterLabel(name)
				switch {
				case kind == "unsupported-date-layout", label != "regexp" && label != "re_replace" && label != "dateparse" && label != "timeparse":
					return filter, label
				case templatedArgs(field(filter, "args")):
					return filter, label + "-templated"
				}
				return filter, label + "-args"
			}
		}
	case "unsupported-selector":
		for _, name := range []string{"selector", "remove"} {
			if node := field(value, name); isString(node) {
				if name == "selector" {
					if _, kind := compileCSSSelection(node.Value, false); kind != "" {
						return node, selectorLabel(node.Value)
					}
				} else if _, ok := compileCSS(node.Value); !ok {
					return node, selectorLabel(node.Value)
				}
			}
		}
		if c := field(value, "case"); c != nil && c.Kind == yaml.MappingNode {
			for i := 0; i < len(c.Content); i += 2 {
				if _, ok := compileCSS(c.Content[i].Value); !ok {
					return c.Content[i], selectorLabel(c.Content[i].Value)
				}
			}
		}
	case "unsupported-field":
		keys := []string{"selector", "text", "filters", "optional", "default", "case"}
		if isHTML {
			keys = append(keys, "attribute", "remove")
		}
		if value.Kind != yaml.MappingNode {
			return value, "shape"
		}
		for i := 0; i < len(value.Content); i += 2 {
			if k := value.Content[i].Value; !slices.Contains(keys, k) {
				return value.Content[i], selectorBlockKeyLabel(k)
			}
		}
		if !isHTML {
			if s := field(value, "selector"); isString(s) {
				if _, _, kind := compileJSONFieldSelection(s.Value); kind != "" {
					return s, jsonSelectorLabel(s.Value)
				}
			}
		}
		return value, "shape"
	}
	return value, ""
}

// templatedArgs reports whether a filter argument holds template text.
func templatedArgs(args *yaml.Node) bool {
	if args == nil {
		return false
	}
	if args.Kind == yaml.ScalarNode {
		return strings.Contains(args.Value, "{{")
	}
	for _, item := range args.Content {
		if templatedArgs(item) {
			return true
		}
	}
	return false
}

// Fixed label vocabularies keep definition text out of reports.

var cardigannFilters = []string{
	"querystring", "timeparse", "dateparse", "regexp", "re_replace", "split", "replace", "trim",
	"prepend", "append", "tolower", "toupper", "urldecode", "urlencode", "timeago", "reltime",
	"fuzzytime", "validfilename", "diacritics", "jsonjoinarray", "hexdump", "strdump", "validate",
	"htmldecode", "htmlencode", "andmatch",
}

func filterLabel(name string) string {
	if slices.Contains(cardigannFilters, name) {
		return name
	}
	return "other"
}

var selectorBlockKeys = []string{"selector", "attribute", "remove", "filters", "case", "text", "optional", "default"}

func selectorBlockKeyLabel(name string) string {
	if slices.Contains(selectorBlockKeys, name) {
		return name
	}
	return "other"
}

var releaseFieldNames = []string{
	"description", "imdb", "imdbid", "tmdbid", "tvdbid", "rageid", "tvmazeid", "traktid", "doubanid",
	"genre", "year", "poster", "banner", "grabs", "files", "downloadvolumefactor", "uploadvolumefactor",
	"minimumratio", "minimumseedtime", "infohash", "magnet", "comments", "author", "booktitle",
	"publisher", "artist", "album", "label", "track", "categorydesc",
}

func fieldNameLabel(name string) string {
	if slices.Contains(releaseFieldNames, name) {
		return name
	}
	return "other"
}

func fieldModifierLabel(modifier string) string {
	switch modifier {
	case "append", "noappend":
		return modifier
	}
	return "other"
}

var cssPseudoNames = []string{
	"has", "eq", "gt", "lt", "nth-of-type", "first-of-type", "last-of-type", "only-child", "only-of-type",
	"nth-last-child", "nth-last-of-type", "empty", "root", "contains", "containsown", "matches", "is",
	"checked", "selected", "enabled", "disabled", "link", "first", "last", "even", "odd", "header", "text",
	"nth-child", "not", "first-child", "last-child",
}

// selectorLabel classifies why a CSS selector is outside the subset.
func selectorLabel(s string) string {
	switch {
	case strings.Contains(s, "{{"):
		return "templated"
	case s == "":
		return "empty"
	}
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '\\':
			i++ // an escaped character
		case c == ':':
			j := i + 1
			if j < len(s) && s[j] == ':' {
				return "pseudo-element"
			}
			for j < len(s) && (s[j] == '-' || ('a' <= s[j]|0x20 && s[j]|0x20 <= 'z')) {
				j++
			}
			name := strings.ToLower(s[i+1 : j])
			switch name {
			case "first-child", "last-child", "first-of-type", "last-of-type", "root", "empty":
				continue
			case "scope", "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type", "not", "has", "contains":
				if _, ok := compileCSS(s); ok || name == "scope" {
					continue
				}
				// Supported name; the argument may be the problem.
				inner := pseudoArgument(s[j:])
				if inner == "" {
					continue
				}
				if _, ok := compileCSS("a:" + name + "(" + inner + ")"); ok {
					continue
				}
				switch name {
				case "not", "has":
					if name == "has" {
						inner = strings.TrimLeft(inner, " \t\r\n\f>+~")
					}
					if label := selectorLabel(inner); label != "" {
						return name + "-" + label
					}
					return name + "-complex"
				case "contains":
					continue
				default:
					return name + "-formula"
				}
			}
			if slices.Contains(cssPseudoNames, name) {
				return ":" + name
			}
			return "pseudo-other"
		case c == '[':
			end := strings.IndexByte(s[i:], ']')
			if end > 0 {
				body := s[i : i+end]
				if strings.Contains(body, "|=") {
					return "attribute-dash"
				}
				if t := strings.TrimSpace(body); strings.HasSuffix(t, " i") || strings.HasSuffix(t, " s") {
					return "attribute-flag"
				}
			}
		}
	}
	if _, ok := compileCSS(s); ok {
		return ""
	}
	return "syntax"
}

// pseudoArgument returns the parenthesised argument at the start of s.
func pseudoArgument(s string) string {
	if !strings.HasPrefix(s, "(") {
		return ""
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[1:i]
			}
		}
	}
	return ""
}

func jsonSelectorLabel(s string) string {
	switch {
	case strings.Contains(s, "{{"):
		return "json-templated"
	case strings.ContainsAny(s, "[]"):
		return "json-index"
	case strings.Contains(s, ":"):
		return "json-pseudo"
	case strings.TrimLeft(s, ".") == "":
		return "json-empty"
	}
	return "json-syntax"
}

func (b *blockerScan) finish() *blockerResult {
	r := b.result
	slices.SortStableFunc(b.all, func(x, y blocker) int {
		if x.Line != y.Line {
			return x.Line - y.Line
		}
		return x.Column - y.Column
	})
	b.all = slices.CompactFunc(b.all, func(x, y blocker) bool { return x == y })
	r.Count = len(b.all)
	r.Ready = r.Count == 0
	r.Blockers = b.all[:min(len(b.all), maxBlockerDetails)]
	kinds, details := map[string]bool{}, map[string]bool{}
	for _, x := range b.all {
		kinds[x.Kind] = true
		label := x.Kind
		if x.Detail != "" {
			label += ":" + x.Detail
		}
		details[label] = true
	}
	for k := range kinds {
		r.blockingKinds = append(r.blockingKinds, k)
	}
	for k := range details {
		r.blockingKindDetail = append(r.blockingKindDetail, k)
	}
	slices.Sort(r.blockingKinds)
	slices.Sort(r.blockingKindDetail)
	return r
}

// description presents the existing inventory's result to an operator.
func (b blocker) description() string {
	reasons := map[string]string{
		"template-compile":           "uses a search template the engine cannot compile",
		"search-path":                "does not provide a usable search path",
		"unsupported-response":       "uses an unsupported search response format",
		"unsupported-preprocessing":  "requires response preprocessing the engine cannot run",
		"unsupported-fields":         "uses unsupported search result fields",
		"unsupported-input":          "uses unsupported search inputs",
		"unsupported-selector":       "uses an unsupported search result selector",
		"unsupported-rows":           "uses an unsupported search result row selector",
		"unsupported-row-filter":     "uses an unsupported search result row filter",
		"unsupported-field-modifier": "uses an unsupported search result field modifier",
		"unsupported-field":          "uses an unsupported search result field format",
		"unsupported-filter":         "uses an unsupported search result filter",
		"unsupported-date-layout":    "uses an unsupported date format",
	}
	reason := reasons[b.Kind]
	if reason == "" {
		reason = "uses an unsupported search construct"
	}
	if b.Detail != "" && b.Detail != "other" {
		reason += " (" + b.Detail + ")"
	}
	return reason
}
