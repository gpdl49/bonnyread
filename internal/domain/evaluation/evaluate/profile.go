package evaluate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// Item is one profile item: a single quality, or a named group whose
// qualities are equal for upgrade purposes (EVL-052).
type Item struct {
	Name      string   `json:"name"`
	Qualities []string `json:"qualities"`
	Allowed   bool     `json:"allowed"`
}

// Profile is a quality profile as the profile store reads it (PRF-088):
// items worst first, cutoff, upgrade settings, the language gate and the CF
// scores already resolved for the slot's score domain.
type Profile struct {
	ID      int64
	Name    string
	Version int64

	Items                 []Item
	Cutoff                string
	UpgradesAllowed       bool
	MinFormatScore        int
	UpgradeUntilScore     int
	UpgradeScoreIncrement int
	// Language is the PCD language gate: an ISO 639 code, "original" or
	// "any"; empty means any (EVL-054).
	Language string
	// Scores maps custom format names to this profile's score.
	Scores map[string]int
}

// ErrInvalidProfile reports a profile that cannot be bound or evaluated.
var ErrInvalidProfile = errors.New("invalid quality profile")

// Compiled is a profile compiled for the hot path (EVL-051, EVL-052). It is
// immutable and safe for concurrent use.
type Compiled struct {
	engine releaseparser.Engine
	Profile
	index        map[string]int // quality id → item index
	cutoff       int
	firstAllowed int
	lastAllowed  int
	formats      *customformat.Index
}

// Validate checks the profile shape without compiling formats.
func Validate(p Profile) error {
	_, err := compileItems(p)
	return err
}

func compileItems(p Profile) (*Compiled, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidProfile, fmt.Sprintf(format, args...))
	}
	if strings.TrimSpace(p.Name) == "" {
		return nil, fail("the profile has no name")
	}
	if len(p.Items) == 0 {
		return nil, fail("the profile has no quality items")
	}
	if p.UpgradeScoreIncrement < 1 {
		return nil, fail("the upgrade score increment must be at least 1")
	}
	c := &Compiled{Profile: p, index: map[string]int{}, cutoff: -1, firstAllowed: -1, lastAllowed: -1}
	names := map[string]bool{}
	for i, item := range p.Items {
		if item.Name == "" || len(item.Qualities) == 0 {
			return nil, fail("item %d has no name or no quality", i+1)
		}
		if names[item.Name] {
			return nil, fail("item %q appears twice", item.Name)
		}
		names[item.Name] = true
		if len(item.Qualities) == 1 && item.Name != item.Qualities[0] {
			if _, isQuality := quality.Lookup(item.Name); isQuality {
				return nil, fail("item %q names another quality", item.Name)
			}
		}
		for _, id := range item.Qualities {
			if _, ok := quality.Lookup(id); !ok {
				return nil, fail("unknown quality %q", id)
			}
			if _, dup := c.index[id]; dup {
				return nil, fail("quality %q appears twice", id)
			}
			c.index[id] = i
		}
		if item.Allowed {
			if c.firstAllowed < 0 {
				c.firstAllowed = i
			}
			c.lastAllowed = i
		}
		if item.Name == p.Cutoff {
			c.cutoff = i
		}
	}
	if c.firstAllowed < 0 {
		return nil, fail("no quality is allowed")
	}
	if c.cutoff < 0 || !p.Items[c.cutoff].Allowed {
		return nil, fail("the cutoff %q is not an allowed item", p.Cutoff)
	}
	return c, nil
}

// Compile validates the profile and compiles the formats it scores. Only
// formats with a non-zero score should be passed (EVL-049). A format that
// fails to compile is disabled and reported (EVL-048); the profile still
// compiles.
func Compile(engine releaseparser.Engine, p Profile, formats []customformat.Format, cache *dotnetregex.Cache) (*Compiled, []customformat.Problem, error) {
	c, err := compileItems(p)
	if err != nil {
		return nil, nil, err
	}
	c.engine = engine
	c.formats = customformat.Compile(formats, customformat.Options{Cache: cache})
	return c, c.formats.Problems(), nil
}

// WithEngine binds the immutable rules to the caller's parsing engine.
func (c *Compiled) WithEngine(engine releaseparser.Engine) *Compiled {
	view := *c
	view.engine = engine
	return &view
}

// QualityIndex returns the item index of a quality, or -1 when the profile
// does not list it. Qualities in one group share an index.
func (c *Compiled) QualityIndex(id string) int {
	if i, ok := c.index[id]; ok {
		return i
	}
	return -1
}

// Allowed reports whether a quality is in an allowed item.
func (c *Compiled) Allowed(id string) bool {
	i := c.QualityIndex(id)
	return i >= 0 && c.Items[i].Allowed
}

// compareQuality orders two qualities by the profile's items.
func (c *Compiled) compareQuality(a, b string) int {
	return compareInt(c.QualityIndex(a), c.QualityIndex(b))
}

func compareInt(a, b int) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	default:
		return 0
	}
}

// CutoffIndex returns the item index of the cutoff.
func (c *Compiled) CutoffIndex() int { return c.cutoff }
