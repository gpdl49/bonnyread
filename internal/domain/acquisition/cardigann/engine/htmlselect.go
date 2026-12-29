package engine

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// This file implements the bounded CSS selector subset that the offline
// fixture extractor accepts for HTML search responses. Cardigann evaluates
// selectors with AngleSharp. The subset covers what can be matched
// deterministically without a browser engine, following Selectors Level 4 and
// AngleSharp where they differ:
//
//   - type selectors and *, #id, .class, with CSS escapes
//   - [attr], [attr=v], [attr~=v], [attr^=v], [attr$=v], [attr*=v] and the
//     AngleSharp extension [attr!=v], which also matches a missing attribute,
//     with quoted or identifier values (case-sensitive values, no flags)
//   - :root, :scope, :empty, :first-child, :last-child, :first-of-type,
//     :last-of-type, :nth-child, :nth-last-child, :nth-of-type,
//     :nth-last-of-type (An+B, odd, even; no "of S")
//   - :not(list), :has(relative list) without :scope inside, and the
//     AngleSharp extension :contains("text") (case-sensitive text content)
//   - descendant, >, + and ~ combinators and comma-separated groups
//
// Namespaces, other pseudo-classes and pseudo-elements
// and attribute flags are rejected. Matching charges a shared step budget so
// that pathological selectors fail with a fixed code.

const (
	maxSelectorBytes     = 1024
	maxSelectorGroups    = 16
	maxSelectorCompounds = 16
	maxSelectorNesting   = 4 // nested :not and :has arguments
	maxSelectorSteps     = 4 << 20
	maxHTMLNodes         = 1 << 17
	maxHTMLDepth         = 512
)

var errSelectorBudget = errors.New("selector budget exhausted")

type cssSelector []cssComplex // comma-separated alternatives

type cssComplex struct {
	lead  byte // inside :has, the combinator from the anchor; otherwise 0
	parts []cssCompound
	combs []byte // combs[i] joins parts[i] and parts[i+1]: ' ', '>', '+' or '~'
}

type cssCompound struct {
	tag     string // lowercase; empty for * or no type selector
	id      string
	classes []string
	attrs   []cssAttr
	pseudos []cssPseudo
}

type cssAttr struct{ name, op, value string }

type cssPseudo struct {
	kind   string      // root, scope, empty, nth, not, has or contains
	a, b   int         // nth matches positions a*k+b for k >= 0
	last   bool        // nth counts from the last sibling
	ofType bool        // nth counts only siblings with the element's name
	text   string      // contains
	list   cssSelector // not and has
}

// compileCSS parses selector into the supported subset. It reports false for
// anything outside the subset, including the empty selector.
func compileCSS(selector string) (cssSelector, bool) { return compileSelectorCSS(selector, false) }

// compileSelectorCSS is compileCSS for an HTML or an XML document. XML element
// and attribute names are case-sensitive.
func compileSelectorCSS(selector string, xml bool) (cssSelector, bool) {
	return parseCSS(selector, xml, nil)
}

func parseCSS(selector string, xml bool, bindings selectorBindings) (cssSelector, bool) {
	if len(selector) > maxSelectorBytes || !utf8.ValidString(selector) || strings.ContainsAny(selector, "{}") ||
		strings.Count(selector, "\x00") != len(bindings) {
		return nil, false
	}
	p := &cssParser{s: selector, xml: xml, bindings: bindings}
	result, ok := p.list(false)
	return result, ok && p.eof() && len(p.bindings) == 0
}

type cssParser struct {
	bindings selectorBindings
	s        string
	i        int
	depth    int  // open :not and :has arguments
	hasArg   int  // open :has arguments
	xml      bool // keep the case of names
}

func (p *cssParser) foldName(name string) string {
	if p.xml {
		return name
	}
	return strings.ToLower(name)
}

func (p *cssParser) eof() bool { return p.i >= len(p.s) }

func (p *cssParser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.s[p.i]
}

func (p *cssParser) take(b byte) bool {
	if p.peek() == b && !p.eof() {
		p.i++
		return true
	}
	return false
}

func (p *cssParser) space() bool {
	start := p.i
	for !p.eof() && strings.IndexByte(" \t\r\n\f", p.s[p.i]) >= 0 {
		p.i++
	}
	return p.i > start
}

// list parses comma-separated complex selectors up to the end of the input or
// a closing parenthesis. A relative list, the argument of :has, may start each
// selector with a combinator.
func (p *cssParser) list(relative bool) (cssSelector, bool) {
	var result cssSelector
	for {
		p.space()
		var lead byte
		if relative {
			lead = ' '
			if b := p.peek(); b == '>' || b == '+' || b == '~' {
				p.i++
				p.space()
				lead = b
			}
		}
		c, ok := p.complex()
		if !ok || len(result) == maxSelectorGroups {
			return nil, false
		}
		c.lead = lead
		result = append(result, c)
		p.space()
		if !p.take(',') {
			return result, p.eof() || p.peek() == ')'
		}
	}
}

func (p *cssParser) complex() (cssComplex, bool) {
	var c cssComplex
	for {
		compound, ok := p.compound()
		if !ok || len(c.parts) == maxSelectorCompounds {
			return c, false
		}
		c.parts = append(c.parts, compound)
		hadSpace := p.space()
		switch b := p.peek(); {
		case b == '>' || b == '+' || b == '~':
			p.i++
			p.space()
			c.combs = append(c.combs, b)
		case p.eof() || b == ',' || b == ')':
			return c, true
		case hadSpace:
			c.combs = append(c.combs, ' ')
		default:
			return c, false
		}
	}
}

func (p *cssParser) compound() (cssCompound, bool) {
	var c cssCompound
	start := p.i
	if !p.take('*') {
		c.tag = p.foldName(p.ident())
	}
	for {
		switch p.peek() {
		case '#':
			p.i++
			if c.id != "" {
				return c, false
			}
			if c.id = p.identifier(true); c.id == "" {
				return c, false
			}
		case '.':
			p.i++
			name := p.identifier(true)
			if name == "" {
				return c, false
			}
			c.classes = append(c.classes, name)
		case '[':
			p.i++
			a, ok := p.attr()
			if !ok {
				return c, false
			}
			c.attrs = append(c.attrs, a)
		case ':':
			p.i++
			pseudo, ok := p.pseudo()
			if !ok {
				return c, false
			}
			c.pseudos = append(c.pseudos, pseudo)
		default:
			return c, p.i > start
		}
	}
}

// ident reads a CSS identifier and decodes its escapes. It returns "" and
// consumes nothing when no valid identifier starts here.
func (p *cssParser) ident() string { return p.identifier(false) }

func (p *cssParser) identifier(allowBinding bool) string {
	start := p.i
	raw := p.s[start:]
	if raw != "" && ('0' <= raw[0] && raw[0] <= '9' || strings.HasPrefix(raw, "--") ||
		len(raw) > 1 && raw[0] == '-' && '0' <= raw[1] && raw[1] <= '9') {
		return ""
	}
	var name strings.Builder
	for !p.eof() {
		b := p.s[p.i]
		if b == '-' || b == '_' || b >= 0x80 || ('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') {
			name.WriteByte(b)
			p.i++
			continue
		}
		if allowBinding && b == selectorMarker {
			name.WriteString(p.bindings.next())
			p.i++
			continue
		}
		if b != '\\' {
			break
		}
		r, ok := p.escape()
		if !ok {
			p.i = start
			return ""
		}
		name.WriteRune(r)
	}
	if p.s[start:p.i] == "-" {
		p.i = start
		return ""
	}
	return name.String()
}

// escape decodes the CSS escape at the cursor: up to six hexadecimal digits
// and one optional white space, or any character other than a line break.
func (p *cssParser) escape() (rune, bool) {
	p.i++ // the backslash
	end := p.i
	for end < len(p.s) && end-p.i < 6 && strings.IndexByte("0123456789abcdefABCDEF", p.s[end]) >= 0 {
		end++
	}
	if end == p.i {
		if p.eof() || p.peek() == selectorMarker || strings.IndexByte("\r\n\f", p.peek()) >= 0 {
			return 0, false
		}
		r, size := utf8.DecodeRuneInString(p.s[p.i:])
		p.i += size
		return r, true
	}
	n, err := strconv.ParseUint(p.s[p.i:end], 16, 32)
	p.i = end
	if strings.HasPrefix(p.s[p.i:], "\r\n") {
		p.i += 2
	} else if !p.eof() && strings.IndexByte(" \t\r\n\f", p.peek()) >= 0 {
		p.i++
	}
	if err != nil || n == 0 || n > utf8.MaxRune || !utf8.ValidRune(rune(n)) {
		return utf8.RuneError, true
	}
	return rune(n), true
}

func (p *cssParser) attr() (cssAttr, bool) {
	p.space()
	a := cssAttr{name: p.foldName(p.ident())}
	if a.name == "" {
		return a, false
	}
	p.space()
	if p.take(']') {
		return a, true
	}
	for _, op := range []string{"=", "~=", "^=", "$=", "*=", "!="} {
		if strings.HasPrefix(p.s[p.i:], op) {
			a.op = op
			p.i += len(op)
			break
		}
	}
	if a.op == "" {
		return a, false
	}
	p.space()
	value, ok := p.value()
	if !ok {
		return a, false
	}
	a.value = value
	p.space()
	return a, p.take(']')
}

func (p *cssParser) value() (string, bool) {
	q := p.peek()
	if q != '"' && q != '\'' {
		v := p.identifier(true)
		return v, v != ""
	}
	p.i++
	var v strings.Builder
	for !p.eof() {
		switch b := p.peek(); b {
		case selectorMarker:
			v.WriteString(p.bindings.next())
			p.i++
		case q:
			p.i++
			return v.String(), true
		case '\r', '\n', '\f':
			return "", false
		case '\\':
			// An escaped line break continues the string.
			if rest := p.s[p.i+1:]; rest != "" && strings.IndexByte("\r\n\f", rest[0]) >= 0 {
				p.i += 2
				if rest[0] == '\r' && strings.HasPrefix(rest[1:], "\n") {
					p.i++
				}
				continue
			}
			r, ok := p.escape()
			if !ok {
				return "", false
			}
			v.WriteRune(r)
		default:
			v.WriteByte(b)
			p.i++
		}
	}
	return "", false
}

func (p *cssParser) pseudo() (cssPseudo, bool) {
	name := strings.ToLower(p.ident())
	ps := cssPseudo{kind: name}
	switch name {
	case "root", "empty":
		return ps, true
	case "scope":
		// Inside :has the scope would be the anchor, which is not modelled.
		return ps, p.hasArg == 0
	case "first-child", "last-child", "first-of-type", "last-of-type":
		return cssPseudo{kind: "nth", b: 1, last: strings.HasPrefix(name, "last-"), ofType: strings.HasSuffix(name, "-of-type")}, true
	case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type", "not", "has", "contains":
	default:
		return ps, false
	}
	if !p.take('(') {
		return ps, false
	}
	p.space()
	switch name {
	case "not", "has":
		if p.depth == maxSelectorNesting {
			return ps, false
		}
		p.depth++
		if name == "has" {
			p.hasArg++
		}
		list, ok := p.list(name == "has")
		p.depth--
		if name == "has" {
			p.hasArg--
		}
		if !ok {
			return ps, false
		}
		ps.list = list
	case "contains":
		value, ok := p.value()
		if !ok {
			return ps, false
		}
		ps.text = value
	default:
		ps = cssPseudo{kind: "nth", last: strings.HasPrefix(name, "nth-last-"), ofType: strings.HasSuffix(name, "-of-type")}
		end := strings.IndexByte(p.s[p.i:], ')')
		if end < 0 {
			return ps, false
		}
		var ok bool
		if ps.a, ps.b, ok = parseNth(p.s[p.i : p.i+end]); !ok {
			return ps, false
		}
		p.i += end
	}
	p.space()
	return ps, p.take(')')
}

var nthFormula = regexp.MustCompile(`^(?:([+-]?[0-9]*)n(?:[ \t\r\n\f]*([+-])[ \t\r\n\f]*([0-9]+))?|([+-]?[0-9]+))$`)

// parseNth parses the An+B argument of the :nth-* pseudo-classes.
func parseNth(s string) (a, b int, ok bool) {
	s = strings.ToLower(strings.Trim(s, " \t\r\n\f"))
	switch s {
	case "odd":
		return 2, 1, true
	case "even":
		return 2, 0, true
	}
	m := nthFormula.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	number := func(text string) int {
		n, err := strconv.Atoi(text)
		if err != nil || n > maxHTMLNodes || n < -maxHTMLNodes {
			ok = false
		}
		return n
	}
	ok = true
	if m[4] != "" {
		b = number(m[4])
		return 0, b, ok
	}
	switch m[1] {
	case "", "+":
		a = 1
	case "-":
		a = -1
	default:
		a = number(m[1])
	}
	if m[3] != "" {
		b = number(m[2] + m[3])
	}
	return a, b, ok
}

// cssMatcher evaluates selectors against one parsed document and charges every
// element visit, comparison, sibling and text node to a shared step budget.
type cssMatcher struct {
	steps int
	scope *html.Node // what :scope matches in the running query
}

func (m *cssMatcher) charge(n int) error {
	m.steps += n
	if m.steps > maxSelectorSteps {
		return errSelectorBudget
	}
	return nil
}

// matches reports whether n itself matches s. Like AngleSharp's Matches, the
// scope is n.
func (m *cssMatcher) matches(n *html.Node, s cssSelector) (bool, error) {
	m.scope = n
	return m.any(n, s)
}

func (m *cssMatcher) any(n *html.Node, s cssSelector) (bool, error) {
	for _, c := range s {
		ok, err := m.matchAt(c, len(c.parts)-1, n, nil)
		if ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// setScope makes root the :scope of a query. A document query is scoped to its
// document element.
func (m *cssMatcher) setScope(root *html.Node) {
	m.scope = root
	if root.Type == html.DocumentNode {
		for child := root.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode {
				m.scope = child
			}
		}
	}
}

// queryAll returns the element descendants of root that match s, in document
// order. Like DOM querySelectorAll, combinators may reach ancestors of root.
func (m *cssMatcher) queryAll(root *html.Node, s cssSelector, limit int) ([]*html.Node, error) {
	m.setScope(root)
	var out []*html.Node
	var walk func(*html.Node) error
	walk = func(n *html.Node) error {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			ok, err := m.any(child, s)
			if err != nil {
				return err
			}
			if ok {
				if len(out) == limit {
					return errSelectorBudget
				}
				out = append(out, child)
			}
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	return out, walk(root)
}

// queryFirst returns the first element descendant of root matching s, or nil.
func (m *cssMatcher) queryFirst(root *html.Node, s cssSelector) (*html.Node, error) {
	m.setScope(root)
	var walk func(*html.Node) (*html.Node, error)
	walk = func(n *html.Node) (*html.Node, error) {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			if ok, err := m.any(child, s); ok || err != nil {
				return child, err
			}
			if found, err := walk(child); found != nil || err != nil {
				return found, err
			}
		}
		return nil, nil
	}
	return walk(root)
}

// matchAt matches c.parts[:i+1] right to left, ending at n. For the argument
// of :has, anchor is the element it is relative to.
func (m *cssMatcher) matchAt(c cssComplex, i int, n, anchor *html.Node) (bool, error) {
	ok, err := m.compound(c.parts[i], n)
	if !ok || err != nil {
		return false, err
	}
	var comb byte
	switch {
	case i > 0:
		comb = c.combs[i-1]
	case anchor == nil:
		return true, nil
	default:
		comb = c.lead
	}
	step := parentElement
	if comb == '+' || comb == '~' {
		step = prevElement
	}
	for p := step(n); p != nil; p = step(p) {
		if err := m.charge(1); err != nil {
			return false, err
		}
		if i == 0 {
			ok = p == anchor
		} else if ok, err = m.matchAt(c, i-1, p, anchor); err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		if comb == '>' || comb == '+' {
			break
		}
	}
	return false, nil
}

// has reports whether some element relative to anchor matches an alternative
// of the :has argument s. It searches only where the combinators can lead: the
// anchor's subtree, or its following siblings and their subtrees.
func (m *cssMatcher) has(anchor *html.Node, s cssSelector) (bool, error) {
	for _, c := range s {
		sibling := c.lead == '+' || c.lead == '~'
		// Whether a match can lie below a child or following sibling.
		deep := c.lead == ' '
		for _, comb := range c.combs {
			deep = deep || comb == ' ' || comb == '>'
		}
		var visit func(*html.Node) (bool, error)
		visit = func(n *html.Node) (bool, error) {
			if err := m.charge(1); err != nil {
				return false, err
			}
			if n.Type != html.ElementNode {
				return false, nil
			}
			if ok, err := m.matchAt(c, len(c.parts)-1, n, anchor); ok || err != nil {
				return ok, err
			}
			if !deep {
				return false, nil
			}
			for child := n.FirstChild; child != nil; child = child.NextSibling {
				if ok, err := visit(child); ok || err != nil {
					return ok, err
				}
			}
			return false, nil
		}
		first := anchor.FirstChild
		if sibling {
			first = anchor.NextSibling
		}
		for n := first; n != nil; n = n.NextSibling {
			if ok, err := visit(n); ok || err != nil {
				return ok, err
			}
			if c.lead == '+' && len(c.parts) == 1 && n.Type == html.ElementNode {
				break // only the next element can match
			}
		}
	}
	return false, nil
}

// position returns the 1-based place of n among its element siblings, counted
// from the first or the last one and optionally only among its own type.
func (m *cssMatcher) position(n *html.Node, last, ofType bool) (int, error) {
	pos := 1
	step := func(s *html.Node) *html.Node {
		if last {
			return s.NextSibling
		}
		return s.PrevSibling
	}
	for s := step(n); s != nil; s = step(s) {
		if err := m.charge(1); err != nil {
			return 0, err
		}
		if s.Type == html.ElementNode && (!ofType || s.Data == n.Data && s.Namespace == n.Namespace) {
			pos++
		}
	}
	return pos, nil
}

func nthMatches(a, b, pos int) bool {
	if a == 0 {
		return pos == b
	}
	return (pos-b)%a == 0 && (pos-b)/a >= 0
}

// empty follows AngleSharp's :empty: no child elements and no text, so
// comments are allowed and white space is not.
func (m *cssMatcher) empty(n *html.Node) (bool, error) {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if err := m.charge(1); err != nil {
			return false, err
		}
		if child.Type == html.ElementNode || child.Type == html.TextNode && child.Data != "" {
			return false, nil
		}
	}
	return true, nil
}

func (m *cssMatcher) compound(c cssCompound, n *html.Node) (bool, error) {
	if err := m.charge(1 + len(c.classes) + len(c.attrs) + len(c.pseudos)); err != nil {
		return false, err
	}
	if n.Type != html.ElementNode || n.Namespace != "" || (c.tag != "" && n.Data != c.tag) {
		return false, nil
	}
	if c.id != "" {
		if v, ok := attribute(n, "id"); !ok || v != c.id {
			return false, nil
		}
	}
	if len(c.classes) > 0 {
		v, _ := attribute(n, "class")
		have := strings.FieldsFunc(v, isHTMLSpace)
		for _, class := range c.classes {
			if !containsString(have, class) {
				return false, nil
			}
		}
	}
	for _, a := range c.attrs {
		v, ok := attribute(n, a.name)
		if a.op == "!=" {
			if ok && v == a.value {
				return false, nil
			}
		} else if !ok || !attrMatches(a, v) {
			return false, nil
		}
	}
	for _, ps := range c.pseudos {
		var ok bool
		var err error
		switch ps.kind {
		case "root":
			ok = n.Parent != nil && n.Parent.Type == html.DocumentNode
		case "scope":
			ok = n == m.scope
		case "empty":
			ok, err = m.empty(n)
		case "nth":
			var pos int
			pos, err = m.position(n, ps.last, ps.ofType)
			ok = nthMatches(ps.a, ps.b, pos)
		case "not":
			ok, err = m.any(n, ps.list)
			ok = !ok
		case "has":
			ok, err = m.has(n, ps.list)
		case "contains":
			var text string
			text, err = m.textContent(n)
			ok = strings.Contains(text, ps.text)
		}
		if !ok || err != nil {
			return false, err
		}
	}
	return true, nil
}

func attrMatches(a cssAttr, v string) bool {
	switch a.op {
	case "":
		return true
	case "=":
		return v == a.value
	case "~=":
		return a.value != "" && containsString(strings.FieldsFunc(v, isHTMLSpace), a.value)
	case "^=":
		return a.value != "" && strings.HasPrefix(v, a.value)
	case "$=":
		return a.value != "" && strings.HasSuffix(v, a.value)
	case "*=":
		return a.value != "" && strings.Contains(v, a.value)
	}
	return false
}

// textContent concatenates the descendant text nodes of n, like the DOM
// textContent property.
func (m *cssMatcher) textContent(n *html.Node) (string, error) {
	var b strings.Builder
	var walk func(*html.Node) error
	walk = func(n *html.Node) error {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if err := m.charge(1 + len(child.Data)/64); err != nil {
				return err
			}
			switch child.Type {
			case html.TextNode:
				b.WriteString(child.Data)
			case html.ElementNode:
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(n)
	return b.String(), err
}

func attribute(n *html.Node, name string) (string, bool) {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == name {
			return a.Val, true
		}
	}
	return "", false
}

func parentElement(n *html.Node) *html.Node {
	if p := n.Parent; p != nil && p.Type == html.ElementNode {
		return p
	}
	return nil
}

func prevElement(n *html.Node) *html.Node {
	for p := n.PrevSibling; p != nil; p = p.PrevSibling {
		if p.Type == html.ElementNode {
			return p
		}
	}
	return nil
}

func isHTMLSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r' }

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// parseHTMLBounded parses a response body as an HTML document and rejects
// trees above the node or depth limits.
func parseHTMLBounded(body string) (*html.Node, bool) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil, false
	}
	nodes := 0
	var walk func(*html.Node, int) bool
	walk = func(n *html.Node, depth int) bool {
		nodes++
		if nodes > maxHTMLNodes || depth > maxHTMLDepth {
			return false
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if !walk(child, depth+1) {
				return false
			}
		}
		return true
	}
	return doc, walk(doc, 0)
}
