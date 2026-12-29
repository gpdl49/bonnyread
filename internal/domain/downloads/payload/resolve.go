package payload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// HostResolver turns one link into what the core needs to stream it (ACQ-157,
// DLD-031). Native host drivers and WASM host plug-ins implement it in P3. A
// resolver never downloads the file. It reports a failure by returning, or
// wrapping, ErrLinkDead, ErrChallenge or a *QuotaError; the resolve step
// classifies other errors as unavailable and discards their text, because it
// may quote the link.
type HostResolver interface {
	Resolve(ctx context.Context, link Link) (Resolution, error)
}

// Resolution is a resolved link: the URL to stream, the request headers and
// cookies to send, and the host's quota state. Every credential field is
// secret.
type Resolution struct {
	URL     Secret
	Headers map[string]Secret
	Cookies []Cookie
	Quota   Quota
	// Folder is true when the link resolved to a folder rather than a file.
	Folder bool
}

// Cookie is one cookie the core sends with the streaming request.
type Cookie struct {
	Name  string
	Value Secret
}

// Quota is the host's remaining allowance after resolution. Zero values mean
// unknown. It feeds the ddl:host:<host> quota buckets (ACQ-158) in P3.
type Quota struct {
	RemainingBytes int64
	ResetAt        time.Time
}

func (r Resolution) validate() error {
	if !validHTTPURL(r.URL.Reveal()) {
		return errResolution
	}
	for name, value := range r.Headers {
		if !validToken(name) || containsFunc(value.Reveal(), isControl) {
			return errResolution
		}
	}
	for _, cookie := range r.Cookies {
		if !validToken(cookie.Name) || containsFunc(cookie.Value.Reveal(), func(r rune) bool { return isControl(r) || r == ';' }) {
			return errResolution
		}
	}
	return nil
}

func validToken(name string) bool {
	return name != "" && !containsFunc(name, func(r rune) bool {
		return r <= ' ' || r >= 0x7f || strings.ContainsRune(`"(),/:;<=>?@[\]{}`, r)
	})
}

func isControl(r rune) bool { return r < ' ' || r == 0x7f }

// Header returns the resolution's headers and cookies as an http.Header for
// the P3 streaming request. The result carries secrets.
func (r Resolution) Header() http.Header {
	header := make(http.Header, len(r.Headers)+1)
	for name, value := range r.Headers {
		header.Set(name, value.Reveal())
	}
	if len(r.Cookies) > 0 {
		pairs := make([]string, 0, len(r.Cookies))
		for _, cookie := range r.Cookies {
			pairs = append(pairs, cookie.Name+"="+cookie.Value.Reveal())
		}
		header.Set("Cookie", strings.Join(pairs, "; "))
	}
	return header
}

var (
	// ErrLinkDead: the host reports the file gone. The link is dropped and
	// recorded in Plan.Dead for blocklisting (ACQ-156).
	ErrLinkDead = errors.New("DDL link is dead")
	// ErrChallenge: the host presented a challenge no configured solver
	// handled (DLD-033 ddl_challenge).
	ErrChallenge = errors.New("DDL host requires a challenge")
	// ErrNoWorkingLinks: no group resolved (DLD-033 ddl_no_working_links).
	ErrNoWorkingLinks = errors.New("no working DDL link groups")
	// ErrUnavailable classifies any other resolver failure.
	ErrUnavailable = errors.New("DDL host unavailable")
	errResolution  = errors.New("DDL host returned an invalid resolution")
)

// QuotaError reports that a host's quota is exhausted until RetryAt (DLD-033
// pauses rather than fails).
type QuotaError struct{ RetryAt time.Time }

func (e *QuotaError) Error() string {
	return "DDL host quota exhausted until " + e.RetryAt.UTC().Format(time.RFC3339)
}

// LinkError is the sanitised failure of one link. It names the host and the
// position of the link, never its URL or the resolver's own error text.
type LinkError struct {
	Group, Link int
	Host        string
	Err         error // ErrLinkDead, ErrChallenge, ErrUnavailable, errResolution or *QuotaError.
}

func (e *LinkError) Error() string {
	return fmt.Sprintf("group %d link %d on %s: %v", e.Group, e.Link, e.Host, e.Err)
}

func (e *LinkError) Unwrap() error { return e.Err }

// Preferences order link groups at grab time (ACQ-156).
type Preferences struct {
	// Hosts lists host names from most to least preferred. Hosts not listed
	// rank after every listed host, in their original order.
	Hosts []string
	// AvoidAbove moves groups larger than this many bytes after every other
	// group ("avoid large downloads"). Zero disables the rule.
	AvoidAbove int64
}

// Plan is the resolved download (the DDLPlan of ACQ-010 and ACQ-156): the
// chosen non-overlapping groups with resolved links, in transfer order, and
// the links found dead or failing along the way.
type Plan struct {
	Groups   []PlannedGroup
	Dead     []LinkError
	Failures []LinkError
}

// PlannedGroup is one chosen group. Index is its position in the input.
type PlannedGroup struct {
	Index    int
	Coverage Coverage
	Size     int64
	Links    []PlannedLink
}

// PlannedLink is one resolved link of a chosen group.
type PlannedLink struct {
	Host       string
	Resolution Resolution
}

// Resolve is the grab-time resolve step (ACQ-156): it orders groups by
// preference, resolves each group's links through hosts, drops groups with a
// dead or failing link, and keeps the first working group for each part of
// the release whose coverage does not overlap a group already chosen.
//
// It is deterministic and sequential; P3 may resolve in parallel behind the
// same contract. When no group resolves it returns the partial plan, whose
// Dead and Failures explain why, with a *QuotaError (earliest retry),
// ErrChallenge or ErrNoWorkingLinks. Without a resolver it returns
// ErrDDLInactive.
func Resolve(ctx context.Context, groups LinkGroups, hosts HostResolver, prefs Preferences) (Plan, error) {
	if hosts == nil {
		return Plan{}, ErrDDLInactive
	}
	if err := groups.Validate(); err != nil {
		return Plan{}, err
	}
	var plan Plan
	for _, index := range order(groups.Groups, prefs) {
		group := groups.Groups[index]
		if slices.ContainsFunc(plan.Groups, func(chosen PlannedGroup) bool { return chosen.Coverage.Overlaps(group.Coverage) }) {
			continue
		}
		planned := PlannedGroup{Index: index, Coverage: group.Coverage, Size: group.Size}
		for position, link := range group.Links {
			if err := ctx.Err(); err != nil {
				return Plan{}, err
			}
			resolution, err := resolveLink(ctx, hosts, link)
			if err != nil {
				failure := LinkError{Group: index, Link: position, Host: link.Host, Err: err}
				if errors.Is(err, ErrLinkDead) {
					plan.Dead = append(plan.Dead, failure)
				} else {
					plan.Failures = append(plan.Failures, failure)
				}
				planned.Links = nil
				break
			}
			planned.Links = append(planned.Links, PlannedLink{Host: link.Host, Resolution: resolution})
		}
		if len(planned.Links) == len(group.Links) {
			plan.Groups = append(plan.Groups, planned)
		}
	}
	if len(plan.Groups) == 0 {
		return plan, plan.failure()
	}
	return plan, nil
}

func resolveLink(ctx context.Context, hosts HostResolver, link Link) (Resolution, error) {
	resolution, err := hosts.Resolve(ctx, link)
	var quota *QuotaError
	switch {
	case err == nil:
		if resolution.validate() != nil {
			return Resolution{}, errResolution
		}
		return resolution, nil
	case errors.As(err, &quota):
		return Resolution{}, &QuotaError{RetryAt: quota.RetryAt}
	case errors.Is(err, ErrLinkDead):
		return Resolution{}, ErrLinkDead
	case errors.Is(err, ErrChallenge):
		return Resolution{}, ErrChallenge
	case ctx.Err() != nil:
		return Resolution{}, ctx.Err()
	}
	return Resolution{}, ErrUnavailable
}

// failure picks the error for a plan with no groups: a quota pause (earliest
// retry) before a challenge before no working links.
func (p Plan) failure() error {
	var quota *QuotaError
	challenge := false
	for _, failure := range p.Failures {
		var q *QuotaError
		if errors.As(failure.Err, &q) && (quota == nil || q.RetryAt.Before(quota.RetryAt)) {
			quota = q
		}
		challenge = challenge || errors.Is(failure.Err, ErrChallenge)
	}
	switch {
	case quota != nil:
		return quota
	case challenge:
		return ErrChallenge
	}
	return ErrNoWorkingLinks
}

func order(groups []LinkGroup, prefs Preferences) []int {
	rank := func(group LinkGroup) int {
		worst := 0
		for _, link := range group.Links {
			r := slices.Index(prefs.Hosts, link.Host)
			if r < 0 {
				r = len(prefs.Hosts)
			}
			worst = max(worst, r)
		}
		return worst
	}
	large := func(group LinkGroup) bool { return prefs.AvoidAbove > 0 && group.Size > prefs.AvoidAbove }
	indices := make([]int, len(groups))
	for i := range indices {
		indices[i] = i
	}
	slices.SortStableFunc(indices, func(a, b int) int {
		ga, gb := groups[a], groups[b]
		if la, lb := large(ga), large(gb); la != lb {
			if la {
				return 1
			}
			return -1
		}
		return rank(ga) - rank(gb)
	})
	return indices
}
