package main

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// This file implements the bounded CSS selector subset that the offline
// fixture extractor accepts for HTML search responses. Cardigann evaluates
// selectors with AngleSharp. The subset covers what can be matched
// deterministically without a browser engine:
//
//   - type selectors and *, #id, .class
//   - [attr], [attr=v], [attr~=v], [attr^=v], [attr$=v], [attr*=v] with
//     quoted or identifier values (case-sensitive values, no flags)
//   - :first-child, :last-child, :first-of-type, :last-of-type, :root and
//     :nth-child, :nth-last-child, :nth-of-type, :nth-last-of-type with
//     N|odd|even
//   - :not(compound) and the AngleSharp extension :contains("text")
//     (case-sensitive text content)
//   - :has(relative selector list) with a leading descendant, >, + or ~, as
//     in CSS Selectors 4: every compound of the relative selector is matched
//     inside the scope that the leading combinator anchors to the element
//   - descendant, >, + and ~ combinators and comma-separated groups
//
// Escapes, namespaces, other pseudo-classes and pseudo-elements, templated
// selectors and attribute flags are rejected. Matching charges a shared step
// budget so that pathological selectors fail with a fixed code.

const (
	maxSelectorBytes     = 1024
	maxSelectorGroups    = 16
	maxSelectorCompounds = 16
	maxSelectorSteps     = 4 << 20
	maxSelectorHasDepth  = 4
	maxHTMLNodes         = 1 << 17
	maxHTMLDepth         = 512
)

var errSelectorBudget = errors.New("selector budget exhausted")

type cssSelector []cssComplex // comma-separated alternatives

type cssComplex struct {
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
	kind string // last-child, nth-[last-](child|of-type), root, not, has, contains
	a, b int    // nth-* matches positions a*k+b for k >= 0
	text string
	not  *cssCompound
	has  []cssRelative
}

// cssRelative is one :has argument, anchored to the element by lead.
type cssRelative struct {
	lead byte // ' ', '>', '+' or '~'
	c    cssComplex
}

// compileCSS parses selector into the supported subset. It reports false for
// anything outside the subset, including the empty selector.
func compileCSS(selector string) (cssSelector, bool) {
	if len(selector) > maxSelectorBytes || !utf8.ValidString(selector) || strings.ContainsAny(selector, "\\{}") {
		return nil, false
	}
	p := &cssParser{s: selector}
	var result cssSelector
	for {
		p.space()
		c, ok := p.complex()
		if !ok || len(result) == maxSelectorGroups {
			return nil, false
		}
		result = append(result, c)
		p.space()
		if p.eof() {
			return result, true
		}
		if !p.take(',') {
			return nil, false
		}
	}
}

type cssParser struct {
	s     string
	i     int
	depth int // open :has arguments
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
		c.tag = strings.ToLower(p.ident())
	}
	for {
		switch p.peek() {
		case '#':
			p.i++
			if c.id != "" {
				return c, false
			}
			if c.id = p.ident(); c.id == "" {
				return c, false
			}
		case '.':
			p.i++
			name := p.ident()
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

func (p *cssParser) ident() string {
	start := p.i
	for !p.eof() {
		b := p.s[p.i]
		if b == '-' || b == '_' || b >= 0x80 || ('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') {
			p.i++
			continue
		}
		break
	}
	name := p.s[start:p.i]
	if name == "" || name == "-" || ('0' <= name[0] && name[0] <= '9') || strings.HasPrefix(name, "--") ||
		(name[0] == '-' && '0' <= name[1] && name[1] <= '9') {
		p.i = start
		return ""
	}
	return name
}

func (p *cssParser) attr() (cssAttr, bool) {
	p.space()
	a := cssAttr{name: strings.ToLower(p.ident())}
	if a.name == "" {
		return a, false
	}
	p.space()
	if p.take(']') {
		return a, true
	}
	for _, op := range []string{"=", "~=", "^=", "$=", "*="} {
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
	if q := p.peek(); q == '"' || q == '\'' {
		end := strings.IndexByte(p.s[p.i+1:], q)
		if end < 0 {
			return "", false
		}
		v := p.s[p.i+1 : p.i+1+end]
		p.i += end + 2
		return v, !strings.ContainsAny(v, "\r\n\f")
	}
	v := p.ident()
	return v, v != ""
}

func (p *cssParser) pseudo() (cssPseudo, bool) {
	name := strings.ToLower(p.ident())
	ps := cssPseudo{kind: name}
	switch name {
	case "first-child":
		ps.kind, ps.b = "nth-child", 1
		return ps, true
	case "first-of-type":
		ps.kind, ps.b = "nth-of-type", 1
		return ps, true
	case "last-of-type":
		ps.kind, ps.b = "nth-last-of-type", 1
		return ps, true
	case "last-child", "root":
		return ps, true
	case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type", "not", "has", "contains":
	default:
		return ps, false
	}
	if !p.take('(') {
		return ps, false
	}
	p.space()
	switch name {
	case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type":
		arg := p.ident()
		if arg == "" {
			start := p.i
			for !p.eof() && '0' <= p.peek() && p.peek() <= '9' {
				p.i++
			}
			arg = p.s[start:p.i]
		}
		switch arg = strings.ToLower(arg); arg {
		case "odd":
			ps.a, ps.b = 2, 1
		case "even":
			ps.a, ps.b = 2, 2
		default:
			n, err := strconv.Atoi(arg)
			if err != nil || n < 1 || n > maxHTMLNodes {
				return ps, false
			}
			ps.b = n
		}
	case "has":
		var ok bool
		if ps.has, ok = p.relativeList(); !ok {
			return ps, false
		}
	case "not":
		inner, ok := p.compound()
		if !ok || len(inner.pseudos) > 0 && containsNot(inner) {
			return ps, false
		}
		ps.not = &inner
	case "contains":
		value, ok := p.value()
		if !ok {
			return ps, false
		}
		ps.text = value
	}
	p.space()
	return ps, p.take(')')
}

// relativeList parses the argument of :has up to its closing parenthesis.
func (p *cssParser) relativeList() ([]cssRelative, bool) {
	if p.depth == maxSelectorHasDepth {
		return nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	var list []cssRelative
	for {
		p.space()
		r := cssRelative{lead: ' '}
		if b := p.peek(); b == '>' || b == '+' || b == '~' {
			r.lead = b
			p.i++
			p.space()
		}
		c, ok := p.complex()
		if !ok || len(list) == maxSelectorGroups {
			return nil, false
		}
		r.c = c
		list = append(list, r)
		if !p.take(',') {
			return list, true
		}
	}
}

func containsNot(c cssCompound) bool {
	for _, ps := range c.pseudos {
		if ps.kind == "not" {
			return true
		}
	}
	return false
}

// cssMatcher evaluates selectors against one parsed document and charges every
// element visit, comparison and text node to a shared step budget.
type cssMatcher struct{ steps int }

func (m *cssMatcher) charge(n int) error {
	m.steps += n
	if m.steps > maxSelectorSteps {
		return errSelectorBudget
	}
	return nil
}

// matches reports whether n itself matches s.
func (m *cssMatcher) matches(n *html.Node, s cssSelector) (bool, error) {
	for _, c := range s {
		ok, err := m.matchAt(c, len(c.parts)-1, n, nil, 0)
		if ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// queryAll returns the element descendants of root that match s, in document
// order. Like DOM querySelectorAll, combinators may reach ancestors of root.
func (m *cssMatcher) queryAll(root *html.Node, s cssSelector, limit int) ([]*html.Node, error) {
	var out []*html.Node
	var walk func(*html.Node) error
	walk = func(n *html.Node) error {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			ok, err := m.matches(child, s)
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
	var walk func(*html.Node) (*html.Node, error)
	walk = func(n *html.Node) (*html.Node, error) {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			if ok, err := m.matches(child, s); ok || err != nil {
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

// matchAt matches the compounds of c up to i at n and its relatives. With a
// non-nil anchor, the leftmost compound must also relate to it by lead.
func (m *cssMatcher) matchAt(c cssComplex, i int, n, anchor *html.Node, lead byte) (bool, error) {
	ok, err := m.compound(c.parts[i], n)
	if !ok || err != nil {
		return false, err
	}
	if i == 0 {
		if anchor == nil {
			return true, nil
		}
		return m.related(anchor, lead, n)
	}
	switch c.combs[i-1] {
	case '>':
		if p := parentElement(n); p != nil {
			return m.matchAt(c, i-1, p, anchor, lead)
		}
	case '+':
		if p := prevElement(n); p != nil {
			return m.matchAt(c, i-1, p, anchor, lead)
		}
	case ' ':
		for p := parentElement(n); p != nil; p = parentElement(p) {
			if ok, err := m.matchAt(c, i-1, p, anchor, lead); ok || err != nil {
				return ok, err
			}
		}
	case '~':
		for p := prevElement(n); p != nil; p = prevElement(p) {
			if ok, err := m.matchAt(c, i-1, p, anchor, lead); ok || err != nil {
				return ok, err
			}
		}
	}
	return false, nil
}

// related reports whether n stands in the comb relation to anchor, as a
// descendant, child, next sibling or later sibling.
func (m *cssMatcher) related(anchor *html.Node, comb byte, n *html.Node) (bool, error) {
	step := parentElement
	if comb == '+' || comb == '~' {
		step = prevElement
	}
	for p := step(n); p != nil; p = step(p) {
		if err := m.charge(1); err != nil {
			return false, err
		}
		if p == anchor {
			return true, nil
		}
		if comb == '>' || comb == '+' {
			break
		}
	}
	return false, nil
}

// has reports whether some element relative to anchor matches one of list.
func (m *cssMatcher) has(anchor *html.Node, list []cssRelative) (bool, error) {
	for _, r := range list {
		sibling := r.lead == '+' || r.lead == '~'
		// Only descendant and child combinators leave the candidate level.
		descend := r.lead == ' ' || slices.Contains(r.c.combs, ' ') || slices.Contains(r.c.combs, '>')
		onlyNext := r.lead == '+' && !slices.Contains(r.c.combs, '+') && !slices.Contains(r.c.combs, '~')
		var search func(n *html.Node) (bool, error)
		search = func(n *html.Node) (bool, error) {
			if ok, err := m.matchAt(r.c, len(r.c.parts)-1, n, anchor, r.lead); ok || err != nil {
				return ok, err
			}
			if !descend {
				return false, nil
			}
			for child := n.FirstChild; child != nil; child = child.NextSibling {
				if child.Type != html.ElementNode {
					continue
				}
				if ok, err := search(child); ok || err != nil {
					return ok, err
				}
			}
			return false, nil
		}
		var first *html.Node
		if sibling {
			first = nextElement(anchor)
		} else {
			first = firstChildElement(anchor)
		}
		for n := first; n != nil; n = nextElement(n) {
			ok, err := search(n)
			if ok || err != nil {
				return ok, err
			}
			if onlyNext {
				break
			}
		}
	}
	return false, nil
}

// position returns the 1-based position of n among its element siblings,
// from the end when last, counting only its element type when ofType.
func (m *cssMatcher) position(n *html.Node, last, ofType bool) (int, error) {
	step := prevElement
	if last {
		step = nextElement
	}
	pos, visited := 1, 1
	for p := step(n); p != nil; p = step(p) {
		visited++
		if !ofType || p.Data == n.Data && p.Namespace == n.Namespace {
			pos++
		}
	}
	return pos, m.charge(visited)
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
		if !ok || !attrMatches(a, v) {
			return false, nil
		}
	}
	for _, ps := range c.pseudos {
		var ok bool
		var err error
		switch ps.kind {
		case "nth-child", "nth-last-child", "nth-of-type", "nth-last-of-type":
			var pos int
			pos, err = m.position(n, strings.HasPrefix(ps.kind, "nth-last-"), strings.HasSuffix(ps.kind, "-of-type"))
			ok = pos == ps.b || (ps.a > 0 && pos >= ps.b && (pos-ps.b)%ps.a == 0)
		case "root":
			ok = n.Parent != nil && n.Parent.Type == html.DocumentNode
		case "has":
			ok, err = m.has(n, ps.has)
		case "last-child":
			ok = nextElement(n) == nil
		case "not":
			ok, err = m.compound(*ps.not, n)
			ok = !ok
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

func firstChildElement(n *html.Node) *html.Node {
	for p := n.FirstChild; p != nil; p = p.NextSibling {
		if p.Type == html.ElementNode {
			return p
		}
	}
	return nil
}

func nextElement(n *html.Node) *html.Node {
	for p := n.NextSibling; p != nil; p = p.NextSibling {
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
