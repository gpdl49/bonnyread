package cond

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// Outcome is a three-valued result. Unknown is never satisfied, in either
// polarity (EVL-042).
type Outcome uint8

const (
	Fail Outcome = iota
	Pass
	Unknown
)

func (o Outcome) String() string {
	switch o {
	case Pass:
		return "pass"
	case Unknown:
		return "unknown"
	default:
		return "fail"
	}
}

// Reason is a condition-stage reason code of EVL-111.
type Reason string

const (
	ReasonFactUnknown    Reason = "FactUnknown"
	ReasonPatternTimeout Reason = "PatternTimeout"
	ReasonEvalDeadline   Reason = "EvalDeadline"
)

// Check is the traced outcome of one condition.
type Check struct {
	Name     string
	Type     Type
	Required bool
	Negate   bool
	// Matched is the condition's result before negation.
	Matched Outcome
	// Outcome is the result after negation. Unknown stays Unknown.
	Outcome Outcome
	// Reason explains an Unknown outcome.
	Reason Reason
	// Fact is the fact the condition read; for FactUnknown, the unknown one.
	Fact Fact
	// Pattern is the index of the matching pattern, or -1.
	Pattern int
	// Span is the matched span in Value, in runes, when Pattern >= 0.
	Span dotnetregex.Span
	// Value is the matched or observed value, for explanations.
	Value string
}

// Group is the traced outcome of the conditions of one type.
type Group struct {
	Type    Type
	Outcome Outcome
	Checks  []Check
}

// Result is the outcome of a Set.
type Result struct {
	// Outcome is Pass when the set matches and Fail when it cannot match.
	// Unknown means it does not match now but could once the unknown
	// checks resolve: facts become known, or a pattern stops timing out.
	Outcome Outcome
	// Unknown lists the checks that leave the result undecided. It is empty
	// unless Outcome is Unknown.
	Unknown []Check
	// Groups is the full trace, filled only in explain mode.
	Groups []Group
}

// Matched reports whether the set matches.
func (r Result) Matched() bool { return r.Outcome == Pass }

// Input is one release's Facts plus the per-release memo of pattern
// results, shared by every Set evaluated against it. Each normalised pattern
// runs at most once per value. An Input is not safe for concurrent use.
type Input struct {
	facts *Facts
	texts map[string]*dotnetregex.Text
	memo  map[memoKey]memoEntry
	// OnPatternTimeout, if set, is called once for each match that times
	// out (bonnyread_regex_timeouts_total, PLT-134).
	OnPatternTimeout func()
}

type memoKey struct {
	pattern *dotnetregex.Regex
	value   string
}

type memoEntry struct {
	span    dotnetregex.Span
	matched bool
	err     error
}

// NewInput prepares facts for evaluation. Facts must not change while the
// Input is in use.
func NewInput(facts *Facts) *Input {
	return &Input{facts: facts, texts: make(map[string]*dotnetregex.Text), memo: make(map[memoKey]memoEntry)}
}

// Facts returns the evaluated facts.
func (in *Input) Facts() *Facts { return in.facts }

func (in *Input) match(ctx context.Context, pattern *dotnetregex.Regex, value string) memoEntry {
	key := memoKey{pattern, value}
	if entry, ok := in.memo[key]; ok {
		return entry
	}
	if err := ctx.Err(); err != nil {
		return memoEntry{err: err} // not memoised: a later context may allow it
	}
	text, ok := in.texts[value]
	if !ok {
		text = dotnetregex.NewText(value)
		in.texts[value] = text
	}
	span, matched, err := pattern.MatchCustomFormat(text)
	if errors.Is(err, dotnetregex.ErrTimeout) && in.OnPatternTimeout != nil {
		in.OnPatternTimeout()
	}
	entry := memoEntry{span: span, matched: matched, err: err}
	in.memo[key] = entry
	return entry
}

// Evaluate applies the custom-format rule of EVL-039: negate inverts each
// condition, conditions are grouped by type, a group matches iff every
// required condition passes and at least one condition passes, and the set
// matches iff every group matches. Unknown checks never pass.
//
// Outside explain mode required conditions run first and the set stops at
// the first required condition that fails (EVL-050). In explain mode every
// condition runs and the result carries the full trace.
func (s *Set) Evaluate(ctx context.Context, in *Input, explain bool) Result {
	checks := make([]*Check, len(s.conditions))
	run := func(index int) *Check {
		if checks[index] == nil {
			check := s.conditions[index].evaluate(ctx, in)
			checks[index] = &check
		}
		return checks[index]
	}
	if explain {
		for index := range s.conditions {
			run(index)
		}
	} else {
		for _, index := range s.required {
			if run(index).Outcome == Fail {
				return Result{Outcome: Fail}
			}
		}
	}

	result := Result{Outcome: Pass}
	var undecided [][]int
	for _, group := range s.groups {
		outcome, blocking := groupOutcome(s, group, run, explain)
		if explain {
			trace := Group{Type: s.conditions[group[0]].Type, Outcome: outcome}
			for _, index := range group {
				trace.Checks = append(trace.Checks, *checks[index])
			}
			result.Groups = append(result.Groups, trace)
		}
		switch outcome {
		case Fail:
			result.Outcome = Fail
			if !explain {
				return Result{Outcome: Fail}
			}
		case Unknown:
			if result.Outcome == Pass {
				result.Outcome = Unknown
			}
			undecided = append(undecided, blocking)
		}
	}
	if result.Outcome == Unknown {
		for _, blocking := range undecided {
			for _, index := range blocking {
				result.Unknown = append(result.Unknown, *checks[index])
			}
		}
	}
	return result
}

// groupOutcome evaluates one type group. For an Unknown group it returns the
// checks whose resolution decides it.
func groupOutcome(s *Set, group []int, run func(int) *Check, explain bool) (Outcome, []int) {
	var required, unknown []int
	for _, index := range group {
		if s.conditions[index].Required {
			required = append(required, index)
		}
	}
	if len(required) > 0 {
		// Every required condition ran already. If all pass, the group has a
		// passing condition and matches.
		for _, index := range required {
			switch run(index).Outcome {
			case Fail:
				return Fail, nil
			case Unknown:
				unknown = append(unknown, index)
			}
		}
		if len(unknown) > 0 {
			return Unknown, unknown
		}
		return Pass, nil
	}
	passed := false
	for _, index := range group {
		switch run(index).Outcome {
		case Pass:
			passed = true
			if !explain {
				return Pass, nil
			}
		case Unknown:
			unknown = append(unknown, index)
		}
	}
	switch {
	case passed:
		return Pass, nil
	case len(unknown) > 0:
		return Unknown, unknown
	default:
		return Fail, nil
	}
}

func (c *compiled) evaluate(ctx context.Context, in *Input) Check {
	check := Check{Name: c.Name, Type: c.Type, Required: c.Required, Negate: c.Negate, Fact: c.spec.fact, Pattern: -1}
	forceFail := false
	if ctx.Err() != nil {
		check.Matched, check.Reason = Unknown, ReasonEvalDeadline
	} else {
		switch c.spec.class {
		case classText:
			c.text(ctx, in, &check)
		case classEnum:
			c.enum(in.facts, &check)
		case classLanguage:
			forceFail = c.language(in.facts, &check)
		case classIndexerFlag:
			c.indexerFlag(in.facts, &check)
		case classIndexer:
			c.indexer(in.facts, &check)
		case classRange:
			c.inRange(in.facts, &check)
		case classBool:
			c.boolean(in.facts, &check)
		}
	}
	switch {
	case check.Matched == Unknown:
		check.Outcome = Unknown
	case forceFail:
		check.Outcome = Fail
	case (check.Matched == Pass) != c.Negate:
		check.Outcome = Pass
	default:
		check.Outcome = Fail
	}
	return check
}

func unknownFact(check *Check, fact Fact) {
	check.Matched, check.Reason, check.Fact = Unknown, ReasonFactUnknown, fact
}

func matched(ok bool) Outcome {
	if ok {
		return Pass
	}
	return Fail
}

// text matches the patterns (OR) against the fact's values. A known-empty
// value is a non-match, so its negation matches (EVL-040).
func (c *compiled) text(ctx context.Context, in *Input, check *Check) {
	values, known := c.spec.strings(in.facts)
	if !known {
		unknownFact(check, c.spec.fact)
		return
	}
	timedOut, deadline := false, false
	for i, pattern := range c.patterns {
		for _, value := range values {
			if value == "" {
				continue
			}
			entry := in.match(ctx, pattern, value)
			switch {
			case entry.err == nil && entry.matched:
				check.Matched, check.Pattern, check.Span, check.Value = Pass, i, entry.span, value
				return
			case errors.Is(entry.err, dotnetregex.ErrTimeout):
				timedOut = true
			case entry.err != nil:
				deadline = true
			}
		}
	}
	switch {
	case deadline:
		check.Matched, check.Reason = Unknown, ReasonEvalDeadline
	case timedOut:
		check.Matched, check.Reason = Unknown, ReasonPatternTimeout
	default:
		check.Matched = Fail
		if len(values) > 0 {
			check.Value = values[0]
		}
	}
}

func (c *compiled) enum(facts *Facts, check *Check) {
	values, known := c.spec.strings(facts)
	if !known {
		unknownFact(check, c.spec.fact)
		return
	}
	check.Value = strings.Join(values, ", ")
	for _, value := range values {
		if value != "" && slices.Contains(c.values, canonical(value)) {
			check.Matched = Pass
			return
		}
	}
	check.Matched = Fail
}

// language follows Sonarr's LanguageSpecification: "original" resolves to
// the Item's original language, Except means "contains any other
// language", and a known-null language list never matches, even negated
// (EVL-040). It reports whether the result ignores negation.
func (c *compiled) language(facts *Facts, check *Check) bool {
	if !facts.Languages.Known {
		unknownFact(check, FactLanguages)
		return false
	}
	languages := facts.Languages.Value
	if languages == nil {
		check.Matched, check.Value = Fail, "null"
		return true
	}
	check.Value = strings.Join(languages, ", ")
	wanted := make([]string, 0, len(c.values))
	anyLanguage := false
	for _, value := range c.values {
		switch value {
		case "original":
			if !facts.OriginalLanguage.Known {
				unknownFact(check, FactOriginalLanguage)
				return false
			}
			wanted = append(wanted, canonical(facts.OriginalLanguage.Value))
		case "any":
			anyLanguage = true
		default:
			wanted = append(wanted, value)
		}
	}
	found := false
	for _, language := range languages {
		listed := anyLanguage || slices.Contains(wanted, canonical(language))
		if listed != c.Except {
			found = true
			break
		}
	}
	check.Matched = matched(found)
	return false
}

func (c *compiled) indexerFlag(facts *Facts, check *Check) {
	if !facts.IndexerFlags.Known {
		unknownFact(check, FactIndexerFlags)
		return
	}
	flags := facts.IndexerFlags.Value
	check.Value = strings.Join(flags.Set, ", ")
	for _, want := range c.values {
		if view, ok := flagViews[want]; ok {
			if view(flags) {
				check.Matched = Pass
				return
			}
			continue
		}
		for _, flag := range flags.Set {
			if canonicalFlag(flag) == want {
				check.Matched = Pass
				return
			}
		}
	}
	check.Matched = Fail
}

func (c *compiled) indexer(facts *Facts, check *Check) {
	missing := false
	for _, want := range c.values {
		if tag, isTag := strings.CutPrefix(want, "tag:"); isTag {
			if !facts.IndexerTags.Known {
				missing = true
				continue
			}
			if slices.ContainsFunc(facts.IndexerTags.Value, func(t string) bool { return strings.EqualFold(t, tag) }) {
				check.Matched, check.Value = Pass, want
				return
			}
			continue
		}
		if definition, ok := strings.CutPrefix(want, "definition:"); ok {
			if !facts.IndexerDefinition.Known {
				missing = true
			} else if strings.EqualFold(facts.IndexerDefinition.Value, definition) {
				check.Matched, check.Value = Pass, want
				return
			}
			continue
		}
		if !facts.IndexerID.Known {
			missing = true
			continue
		}
		if facts.IndexerID.Value == want {
			check.Matched, check.Value = Pass, want
			return
		}
	}
	if missing {
		unknownFact(check, FactIndexer)
		return
	}
	check.Matched, check.Value = Fail, facts.IndexerID.Value
}

func (c *compiled) inRange(facts *Facts, check *Check) {
	value, known := c.spec.number(facts)
	if !known {
		unknownFact(check, c.spec.fact)
		return
	}
	check.Value = strconv.FormatFloat(value, 'f', -1, 64)
	above := value >= c.min
	if c.spec.exclusiveMin {
		above = value > c.min
	}
	check.Matched = matched(above && value <= c.max)
}

func (c *compiled) boolean(facts *Facts, check *Check) {
	value, known := c.spec.boolean(facts)
	if !known {
		unknownFact(check, c.spec.fact)
		return
	}
	check.Value = strconv.FormatBool(value)
	check.Matched = matched(value)
}
