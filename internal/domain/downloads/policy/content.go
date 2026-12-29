package policy

import (
	"bufio"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
)

// ContentMode is a FileContentPolicy mode (DLD-062).
type ContentMode string

const (
	Denylist  ContentMode = "denylist"
	Allowlist ContentMode = "allowlist"
)

// OnBlocked is what a checkpoint does with blocked files (DLD-062).
type OnBlocked string

const (
	SkipFiles OnBlocked = "skip_files"
	FailIfAll OnBlocked = "fail_if_all"
	FailIfAny OnBlocked = "fail_if_any"
)

// ContentPolicy is one FileContentPolicy row; there is one per media kind.
type ContentPolicy struct {
	MediaKind    string
	Mode         ContentMode
	Rules        []string
	OnBlocked    OnBlocked
	PushToClient bool
	SourceURL    string
}

// MaxRules bounds a rule list.
const MaxRules = 2000

// ErrRule reports an invalid rule.
var ErrRule = errors.New("invalid file-content rule")

// ParseList reads a rule list in the Cleanuparr format: one glob or
// "regex:<pattern>" per line; blank lines and lines starting with '#' are
// ignored (DLD-062). Every rule is validated.
func ParseList(text string) ([]string, error) {
	var rules []string
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rules = append(rules, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if _, err := Compile(rules); err != nil {
		return nil, err
	}
	return rules, nil
}

// Matcher matches file paths against compiled rules.
type Matcher struct {
	globs   []string
	regexes []*regexp.Regexp
}

// Compile validates and compiles rules. Globs match case-insensitively
// against the base name, or against the whole slash-separated path when the
// glob contains '/'. "regex:" rules match the whole relative path.
func Compile(rules []string) (Matcher, error) {
	if len(rules) > MaxRules {
		return Matcher{}, fmt.Errorf("%w: at most %d rules", ErrRule, MaxRules)
	}
	var m Matcher
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			return Matcher{}, fmt.Errorf("%w: empty rule", ErrRule)
		}
		if pattern, ok := strings.CutPrefix(rule, "regex:"); ok {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return Matcher{}, fmt.Errorf("%w: %q: %v", ErrRule, rule, err)
			}
			m.regexes = append(m.regexes, re)
			continue
		}
		glob := strings.ToLower(rule)
		if _, err := path.Match(glob, ""); err != nil {
			return Matcher{}, fmt.Errorf("%w: %q", ErrRule, rule)
		}
		m.globs = append(m.globs, glob)
	}
	return m, nil
}

// Match reports whether any rule matches a relative file path.
func (m Matcher) Match(name string) bool {
	name = strings.ReplaceAll(name, "\\", "/")
	lower := strings.ToLower(name)
	base := path.Base(lower)
	for _, glob := range m.globs {
		target := base
		if strings.Contains(glob, "/") {
			target = lower
		}
		if ok, _ := path.Match(glob, target); ok {
			return true
		}
	}
	for _, re := range m.regexes {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// Verdict is a DownloadFile verdict.
type Verdict string

const (
	Allow Verdict = "allow"
	Skip  Verdict = "skip"
	Deny  Verdict = "deny"
)

// FileVerdict is one file's class and verdict.
type FileVerdict struct {
	Index   int
	Path    string
	Size    int64
	Class   fileclass.Class
	Verdict Verdict
	// Blocked is true when content policy, not class handling, refused it.
	Blocked bool
}

// ContentCheck is the outcome of checking a file list.
type ContentCheck struct {
	Files []FileVerdict
	// Media counts media-class files; MediaBlocked those of them blocked.
	Media, MediaBlocked int
	// AnyBlocked is true when a file was denied by the rules or as an
	// executable or dangerous file.
	AnyBlocked  bool
	WantedBytes int64
}

// AllMediaBlocked reports DLD-063: every file of the media class is
// blocked. A list without media files (for example an archive set) is not.
func (c ContentCheck) AllMediaBlocked() bool { return c.Media > 0 && c.MediaBlocked == c.Media }

// Unwanted returns the indexes to skip: denied files and samples.
func (c ContentCheck) Unwanted() []int {
	var out []int
	for _, f := range c.Files {
		if f.Verdict != Allow {
			out = append(out, f.Index)
		}
	}
	return out
}

// Check classifies each file with the extension registry (IMP-005) and
// applies the policy. Executable and dangerous files are always denied;
// samples are skipped but never count as blocked content; archives are not
// blocked while extraction is enabled for the client, and comic archives
// are media for comics (DLD-066).
func (p ContentPolicy) Check(files []dlclient.File, extraction bool) (ContentCheck, error) {
	matcher, err := Compile(p.Rules)
	if err != nil {
		return ContentCheck{}, err
	}
	kind := fileclass.Kind(p.MediaKind)
	var out ContentCheck
	for _, file := range files {
		class := fileclass.Of(file.Path, kind)
		v := FileVerdict{Index: file.Index, Path: file.Path, Size: file.Size, Class: class, Verdict: Allow}
		switch class {
		case fileclass.Executable, fileclass.Dangerous:
			v.Verdict, v.Blocked = Deny, true
		case fileclass.Sample:
			v.Verdict = Skip
		case fileclass.Archive:
			if !extraction && p.ruleBlocks(matcher, file.Path) {
				v.Verdict, v.Blocked = Deny, true
			}
		default:
			if p.ruleBlocks(matcher, file.Path) {
				v.Verdict, v.Blocked = Deny, true
			}
		}
		if class == fileclass.Media {
			out.Media++
			if v.Blocked {
				out.MediaBlocked++
			}
		}
		if v.Blocked {
			out.AnyBlocked = true
		}
		if v.Verdict == Allow {
			out.WantedBytes += file.Size
		}
		out.Files = append(out.Files, v)
	}
	return out, nil
}

func (p ContentPolicy) ruleBlocks(m Matcher, name string) bool {
	if p.Mode == Allowlist {
		return !m.Match(name)
	}
	return m.Match(name)
}

// ContentOutcome is a checkpoint decision.
type ContentOutcome struct {
	// Fail is the typed failure reason, or "".
	Fail string
	// Skip lists the file indexes the adapter must skip.
	Skip []int
}

// Checkpoint1 is the grab checkpoint (DLD-063): if every media file is
// blocked the grab fails with grab_content_blocked; otherwise the blocked
// files are recorded as skipped.
func Checkpoint1(check ContentCheck) ContentOutcome {
	if check.AllMediaBlocked() {
		return ContentOutcome{Fail: "grab_content_blocked"}
	}
	return ContentOutcome{Skip: check.Unwanted()}
}

// Checkpoint2 is the post-metadata checkpoint (DLD-064). With file
// selection the adapter skips unwanted files, unless the policy fails on
// any blocked file; without it on_blocked decides.
func Checkpoint2(p ContentPolicy, check ContentCheck, fileSelection bool) ContentOutcome {
	switch {
	case check.AllMediaBlocked():
		return ContentOutcome{Fail: "content_blocked"}
	case p.OnBlocked == FailIfAny && check.AnyBlocked:
		return ContentOutcome{Fail: "content_blocked"}
	case fileSelection:
		return ContentOutcome{Skip: check.Unwanted()}
	default:
		return ContentOutcome{}
	}
}

// DefaultContentRules is the default denylist of every media kind: link
// and script droppers Cleanuparr's malware list names by pattern. Classes
// already deny executables and dangerous extensions.
var DefaultContentRules = []string{"*.lnk", "*.scr", "*.zipx", "*.arj", "*sample*.exe", "regex:(?i)\\.(mkv|mp4|avi)\\.(exe|scr|bat|cmd|lnk)$"}

// DefaultContentPolicies seeds one denylist policy per media kind.
func DefaultContentPolicies(kinds ...string) []ContentPolicy {
	out := make([]ContentPolicy, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, ContentPolicy{MediaKind: kind, Mode: Denylist, Rules: append([]string(nil), DefaultContentRules...), OnBlocked: SkipFiles})
	}
	return out
}
