package irc

import (
	"bytes"
	"errors"
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"
)

// Announce is one parsed announce: the variables mapped onto the fields
// that acquisition and evaluation read (ACQ-140). Fields an announce does
// not carry stay zero; Size 0 means unknown.
type Announce struct {
	Definition  string   `json:"definition"`
	Channel     string   `json:"channel"`
	ReleaseName string   `json:"releaseName"`
	TorrentID   string   `json:"torrentId,omitempty"`
	InfoURL     string   `json:"infoUrl,omitempty"`
	DownloadURL string   `json:"-"` // carries secrets from indexer settings
	MagnetURI   string   `json:"-"`
	Size        int64    `json:"size,omitempty"`
	Category    string   `json:"category,omitempty"`
	Uploader    string   `json:"uploader,omitempty"`
	Type        string   `json:"announceType,omitempty"` // new, checked, promo, promo_gp, resurrected
	Origin      string   `json:"origin,omitempty"`       // P2P, SCENE, O-SCENE, INTERNAL
	Tags        []string `json:"tags,omitempty"`
	Year        int      `json:"year,omitempty"`
	Freeleech   bool     `json:"freeleech,omitempty"`
	// DownloadFactor and UploadFactor are the canonical factors (ACQ-061);
	// FactorsKnown is false when the announce carried no freeleech fact.
	DownloadFactor float64   `json:"downloadFactor"`
	UploadFactor   float64   `json:"uploadFactor"`
	FactorsKnown   bool      `json:"factorsKnown"`
	ReceivedAt     time.Time `json:"receivedAt"`
}

// ErrReleaseName is returned when an announce has no release name.
var ErrReleaseName = errors.New("announce has no releaseName or torrentName")

// Build maps captured variables onto an Announce (autobrr's mappings,
// MapVars and templated URLs). settings are the indexer's setting values,
// which templates may reference (for example a passkey); base overrides the
// definition's first URL when set.
func (d *Definition) Build(channel *Channel, captured map[string]string, settings map[string]string, base string) (Announce, error) {
	p := channel.Parse
	vars := make(map[string]string, len(captured)+8)
	for k, v := range captured {
		vars[k] = v
	}
	for key, values := range p.Mappings {
		if value, ok := vars[key]; ok {
			for k, v := range values[value] {
				vars[k] = v
			}
		}
	}
	a := Announce{Definition: d.Identifier, Channel: channel.Name, DownloadFactor: 1, UploadFactor: 1}
	name := first(vars, "releaseName", "torrentName")
	if name == "" {
		return a, ErrReleaseName
	}
	a.ReleaseName = html.UnescapeString(name)
	a.TorrentID = vars["torrentId"]
	a.Category = vars["category"]
	if sub := vars["subCategory"]; sub != "" && a.Category != "" {
		a.Category += "/" + sub
	}
	a.Type = announceType(vars["announceType"])
	if fl, ok := vars["freeleech"]; ok {
		if equalAny(fl, "1", "fl", "free", "freeleech", "freeleech!", "yes", "VIP", "★") {
			a.Freeleech, a.DownloadFactor = true, 0
		}
		a.FactorsKnown = true
	}
	if raw, ok := vars["freeleechPercent"]; ok {
		if percent, err := strconv.Atoi(strings.TrimSpace(strings.ReplaceAll(raw, "%", ""))); err == nil && percent >= 0 && percent <= 100 {
			a.Freeleech, a.DownloadFactor = percent > 0, 1-float64(percent)/100
			a.FactorsKnown = true
		}
	}
	if raw, ok := vars["downloadVolumeFactor"]; ok {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f >= 0 && f <= 1 {
			a.DownloadFactor = math.Round(f*100) / 100
			a.Freeleech, a.FactorsKnown = a.DownloadFactor < 1, true
		}
	}
	if raw, ok := vars["uploadVolumeFactor"]; ok {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f >= 0 {
			a.UploadFactor, a.FactorsKnown = f, true
		}
	}
	a.Uploader = vars["uploader"]
	if raw := vars["torrentSize"]; raw != "" {
		raw = strings.Replace(raw, ",", ".", 1)
		if p.ForceSizeUnit != "" {
			raw += " " + p.ForceSizeUnit
		}
		if size, ok := ParseSize(raw, p.SizeUnits == "binary"); ok {
			a.Size = size
		}
	}
	if raw := vars["torrentSizeBytes"]; raw != "" {
		if size, err := strconv.ParseInt(raw, 10, 64); err == nil && size > 0 {
			a.Size = size
		}
	}
	if equalAny(vars["scene"], "true", "yes", "1") {
		a.Origin = "SCENE"
	}
	if origin := vars["origin"]; origin != "" {
		a.Origin = origin
	}
	if equalAny(vars["internal"], "internal", "yes", "1") {
		a.Origin = "INTERNAL"
	}
	if year, err := strconv.Atoi(vars["year"]); err == nil {
		a.Year = year
	}
	if tags := vars["tags"]; tags != "" && tags != "*" {
		for _, tag := range strings.Split(tags, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				a.Tags = append(a.Tags, tag)
			}
		}
	}

	merged := make(map[string]string, len(vars)+len(settings))
	for k, v := range vars {
		merged[k] = v
	}
	for k, v := range settings {
		merged[k] = v
	}
	for _, key := range p.Match.Encode {
		if v, ok := merged[key]; ok {
			merged[key] = url.QueryEscape(v)
		}
	}
	if base == "" {
		base = d.BaseURL()
	}
	var err error
	if a.InfoURL, err = templateURL(base, p.Match.info, merged); err != nil {
		return a, err
	}
	if a.DownloadURL, err = templateURL(base, p.Match.download, merged); err != nil {
		return a, err
	}
	if p.Match.magnet != nil {
		if a.MagnetURI, err = render(p.Match.magnet, merged); err != nil {
			return a, err
		}
	}
	if p.Match.name != nil {
		if a.ReleaseName, err = render(p.Match.name, merged); err != nil {
			return a, err
		}
	}
	return a, nil
}

func render(t *template.Template, vars map[string]string) (string, error) {
	var out bytes.Buffer
	if err := t.Execute(&out, vars); err != nil {
		return "", ErrTemplate
	}
	return out.String(), nil
}

// templateURL renders a URL template and joins its path and query onto the
// base URL. Like autobrr, the template's own scheme and host are dropped, so
// a definition cannot send a download elsewhere.
func templateURL(base string, t *template.Template, vars map[string]string) (string, error) {
	if t == nil {
		return "", nil
	}
	text, err := render(t, vars)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return "", ErrTemplate
	}
	joined, err := url.JoinPath(base, parsed.Path)
	if err != nil {
		return "", ErrTemplate
	}
	out, err := url.Parse(joined)
	if err != nil {
		return "", ErrTemplate
	}
	out.RawQuery = parsed.RawQuery
	return out.String(), nil
}

func first(vars map[string]string, names ...string) string {
	for _, n := range names {
		if v := vars[n]; v != "" {
			return v
		}
	}
	return ""
}

func equalAny(value string, options ...string) bool {
	for _, o := range options {
		if strings.EqualFold(value, o) {
			return true
		}
	}
	return false
}

// announceType normalises autobrr's announce types (04-evaluation §3.5
// enumerations compare lower-cased).
func announceType(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "NEW":
		return "new"
	case "CHECKED":
		return "checked"
	case "PROMO":
		return "promo"
	case "PROMO_GP", "PROMO GP":
		return "promo_gp"
	case "RESURRECTED":
		return "resurrected"
	default:
		return ""
	}
}

var sizePattern = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*([KMGTPE]?)(I?)(B?)\s*$`)

// ParseSize parses a human size such as "2.45 GB" or "1.62 GiB". Decimal
// units are powers of 1000 and IEC units powers of 1024, as humanize does;
// binary treats decimal labels as powers of 1024 (sizeunits: binary).
func ParseSize(raw string, binary bool) (int64, bool) {
	m := sizePattern.FindStringSubmatch(strings.ToUpper(raw))
	if m == nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	base := 1000.0
	if m[3] == "I" || binary {
		base = 1024
	}
	exp := strings.Index("KMGTPE", m[2]) + 1
	if m[2] == "" {
		exp = 0
	}
	size := value * math.Pow(base, float64(exp))
	if size <= 0 || size > math.MaxInt64/2 {
		return 0, false
	}
	return int64(size), true
}

var formatting = regexp.MustCompile("\x03(?:\\d{1,2}(?:,\\d{1,2})?)?|\x04[0-9A-Fa-f]{0,6}(?:,[0-9A-Fa-f]{6})?|[\x02\x0f\x11\x16\x1d\x1e\x1f]")

// CleanMessage removes IRC formatting codes (bold, colour, italics, ...)
// and surrounding space from a message.
func CleanMessage(text string) string {
	return strings.TrimSpace(formatting.ReplaceAllString(text, ""))
}

// Assembler collects the lines of one channel's announces. A single-line
// channel completes on every matching line; a multi-line channel completes
// after its last pattern. A line that breaks a multi-line sequence starts a
// new one.
type Assembler struct {
	parse *Parse
	next  int
	vars  map[string]string
}

// NewAssembler returns the line assembler for a channel.
func NewAssembler(channel *Channel) *Assembler { return &Assembler{parse: channel.Parse} }

// Add feeds one cleaned line. It returns the captured variables when the
// line completes an announce.
func (a *Assembler) Add(line string) (map[string]string, bool) {
	for attempt := 0; attempt < 2; attempt++ {
		if a.next == 0 {
			a.vars = map[string]string{}
		}
		if a.parse.Lines[a.next].Match(a.vars, line) {
			a.next++
			if a.next == len(a.parse.Lines) {
				vars := a.vars
				a.next, a.vars = 0, nil
				return vars, true
			}
			return nil, false
		}
		if a.next == 0 {
			return nil, false
		}
		// Retry this line as the first line of a new announce.
		a.next, a.vars = 0, nil
	}
	return nil, false
}
