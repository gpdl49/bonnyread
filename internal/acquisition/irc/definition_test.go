package irc

import (
	"strings"
	"testing"
	"time"
)

func mustLoad(t *testing.T, name string) *Definition {
	t.Helper()
	for _, f := range Baseline() {
		if f.Name == name+".yaml" {
			def, err := Load(f.Data)
			if err != nil {
				t.Fatalf("load %s: %v", name, err)
			}
			return def
		}
	}
	t.Fatalf("baseline has no %s", name)
	return nil
}

func TestBaselineDefinitionsValidate(t *testing.T) {
	files := Baseline()
	if len(files) < 5 {
		t.Fatalf("baseline has %d files", len(files))
	}
	for _, f := range files {
		r := Validate(f.Name, f.Data)
		if !r.Valid || len(r.Errors) > 0 {
			t.Errorf("%s: valid=%v errors=%v", f.Name, r.Valid, r.Errors)
		}
		if r.DefID == "" || r.Meta.ID != r.DefID || r.Meta.Name == "" || len(r.Meta.Links) == 0 {
			t.Errorf("%s: meta %+v", f.Name, r.Meta)
		}
	}
	if notice := string(BaselineNotice()); !strings.Contains(notice, "GPL-2.0-or-later") || !strings.Contains(notice, BaselineCommit) {
		t.Fatal("baseline NOTICE must carry the licence and the source commit")
	}
}

// secretSettings fills every setting with a recognisable value.
func secretSettings(def *Definition) (map[string]string, []string) {
	settings := map[string]string{}
	var secrets []string
	for _, name := range def.SettingNames() {
		value := "value-of-" + strings.ReplaceAll(name, ".", "-")
		settings[name] = value
		if def.Secret(name) {
			secrets = append(secrets, value)
		}
	}
	return settings, secrets
}

// TestBaselineSamplesBecomeReleases feeds each definition's own sample
// lines through the announce pipeline.
func TestBaselineSamplesBecomeReleases(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, f := range Baseline() {
		def, err := Load(f.Data)
		if err != nil {
			t.Fatal(err)
		}
		settings, secrets := secretSettings(def)
		for ci := range def.IRC.Channels {
			channel := &def.IRC.Channels[ci]
			// Multi-line channels: combine the first test of every line.
			var lines []string
			for _, line := range channel.Parse.Lines {
				if len(line.Tests) == 0 {
					t.Fatalf("%s: line without tests", f.Name)
				}
				lines = append(lines, line.Tests[0].Line)
			}
			b := Binding{Channel: channel.Name, IndexerID: "idx", Priority: 25, Definition: def, DefChannel: channel,
				Settings: settings, Secrets: secrets}
			got, incomplete := Inject(Network{ID: "n1", Name: "Fake"}, b, lines, at)
			if len(got) != 1 || incomplete != 0 {
				t.Fatalf("%s: %d announces, %d incomplete", f.Name, len(got), incomplete)
			}
			r := got[0].Release
			if r.Title == "" || r.Protocol != "torrent" || r.Priority != 25 || !r.PublishedAt.Equal(at) {
				t.Errorf("%s: release %+v", f.Name, r)
			}
			if got[0].Announce.TorrentID == "" || r.Key != TorrentKey(got[0].Announce.TorrentID) {
				t.Errorf("%s: key %q for torrent id %q", f.Name, r.Key, got[0].Announce.TorrentID)
			}
			if r.Download == "" || !strings.HasPrefix(r.Download, def.BaseURL()) {
				t.Errorf("%s: download %q", f.Name, r.Download)
			}
			usesSecret := false
			for _, s := range secrets {
				usesSecret = usesSecret || strings.Contains(r.Download, s)
				for name, v := range r.Attributes {
					if strings.Contains(v, s) {
						t.Errorf("%s: attribute %s carries a secret", f.Name, name)
					}
				}
				if strings.Contains(r.GUID, s) {
					t.Errorf("%s: GUID carries a secret", f.Name)
				}
			}
			if !usesSecret {
				t.Errorf("%s: download URL uses no secret setting", f.Name)
			}
			if r.Attributes[AttrOrigin] != OriginIRC || r.Attributes[AttrChannel] != channel.Name {
				t.Errorf("%s: attributes %v", f.Name, r.Attributes)
			}
		}
	}
}

func TestMultiLineAnnounceFacts(t *testing.T) {
	def := mustLoad(t, "btn")
	channel := &def.IRC.Channels[0]
	settings, secrets := secretSettings(def)
	b := Binding{Channel: channel.Name, IndexerID: "7", Definition: def, DefChannel: channel, Settings: settings, Secrets: secrets}
	lines := []string{
		"\x02NOW BROADCASTING!\x02 [ Invented Show S01E02 1080p WEB-DL DD 5.1 H.264 - GRP ]",
		"[ Title: S01E02 ] [ Series: Invented Show ]",
		"[ 2024 ] [ Episode ] [ MKV | x264 | WEB | P2P | TVDB: 1 | 2.45 GB ] [ Uploader: someone ]",
		"[ https://broadcasthe.net/torrents.php?id=11 / https://broadcasthe.net/torrents.php?action=download&id=22 ]",
	}
	got, incomplete := Inject(Network{ID: "n"}, b, lines, time.Now())
	if len(got) != 1 || incomplete != 0 {
		t.Fatalf("got %d announces, %d incomplete", len(got), incomplete)
	}
	a := got[0].Announce
	if a.ReleaseName != "Invented Show S01E02 1080p WEB-DL DD 5.1 H.264 - GRP" || a.Size != 2_450_000_000 ||
		a.Uploader != "someone" || a.Category != "Episode" || a.TorrentID != "22" || a.Year != 2024 {
		t.Fatalf("announce %+v", a)
	}
	if a.InfoURL != "https://broadcasthe.net/torrents.php?id=11&torrentid=22" {
		t.Fatalf("info URL %q", a.InfoURL)
	}
	// A broken sequence restarts at the line that breaks it.
	asm := NewAssembler(channel)
	if _, done := asm.Add(CleanMessage(lines[0])); done {
		t.Fatal("first line completed an announce")
	}
	if _, done := asm.Add(CleanMessage(lines[0])); done {
		t.Fatal("restart completed an announce")
	}
	for _, l := range lines[1:3] {
		asm.Add(CleanMessage(l))
	}
	if vars, done := asm.Add(CleanMessage(lines[3])); !done || vars["torrentId"] != "22" {
		t.Fatalf("restarted sequence: done=%v vars=%v", done, vars)
	}
}

func TestMappingsAndFreeleech(t *testing.T) {
	def := mustLoad(t, "beyondhd")
	channel := &def.IRC.Channels[0]
	b := Binding{Channel: channel.Name, IndexerID: "1", Definition: def, DefChannel: channel,
		Settings: map[string]string{"rsskey": "K"}, Secrets: []string{"K"}, BaseURL: "https://mirror.example/"}
	line := "New Torrent: Invented Film 2021 1080p BluRay x264-GRP [50% FL] Category: Movies By: up Size: 6.09 GiB Link: https://beyond-hd.me/torrents/autodl?id=345"
	got, _ := Inject(Network{ID: "n"}, b, []string{line}, time.Now())
	if len(got) != 1 {
		t.Fatal("no announce")
	}
	a, r := got[0].Announce, got[0].Release
	if !a.FactorsKnown || a.DownloadFactor != 0.5 || a.UploadFactor != 1 || !a.Freeleech {
		t.Fatalf("factors %+v", a)
	}
	if r.Attributes[AttrDownloadFactor] != "0.5" || r.Attributes[AttrUploader] != "up" || r.Attributes[AttrCategory] != "Movies" {
		t.Fatalf("attributes %v", r.Attributes)
	}
	if r.Download != "https://mirror.example/torrent/download/auto.345.K" {
		t.Fatalf("download %q", r.Download)
	}
	if want, _ := ParseSize("6.09 GiB", false); a.Size != want || want == 0 {
		t.Fatalf("size %d", a.Size)
	}
}

func TestLoadRejectsBrokenDefinitions(t *testing.T) {
	base := `---
version: 2
name: Fake
identifier: fake
urls: [https://fake.example/]
protocol: torrent
irc:
  network: Fake
  server: irc.fake.example
  port: 6697
  tls: true
  channels:
    - name: "#announce"
      announcers: [Bot]
      parse:
        type: single
        lines:
          - pattern: 'New: (?P<releaseName>.+) id=(?P<torrentId>\d+)'
            tests:
              - line: 'New: Some.Release id=5'
                expect:
                  releaseName: Some.Release
                  torrentId: "5"
        match:
          downloadurl: "/dl/{{ .torrentId }}"
`
	if r := Validate("fake.yaml", []byte(base)); !r.Valid {
		t.Fatalf("base definition invalid: %v", r.Errors)
	}
	for name, mutate := range map[string]func(string) string{
		"regex":    func(s string) string { return strings.Replace(s, `(?P<releaseName>.+)`, `(?P<releaseName>.+`, 1) },
		"template": func(s string) string { return strings.Replace(s, "{{ .torrentId }}", "{{ .torrentId ", 1) },
		"test":     func(s string) string { return strings.Replace(s, `torrentId: "5"`, `torrentId: "6"`, 1) },
		"yaml":     func(s string) string { return s + "\n---\nname: two\n" },
		"channel":  func(s string) string { return strings.Replace(s, "channels:", "channelz:", 1) },
	} {
		if r := Validate("fake.yaml", []byte(mutate(base))); r.Valid {
			t.Errorf("%s: broken definition validated", name)
		}
	}
	tomb := Validate("deprecated/old.yaml", []byte("identifier: old\nname: Old\nreason: Tracker shut down\nalias_of: new\n"))
	if !tomb.Valid || tomb.Meta.Tombstone == nil || tomb.Meta.Tombstone.AliasOf != "new" || tomb.DefID != "old" {
		t.Fatalf("tombstone %+v", tomb)
	}
}

func TestParseSizeAndClean(t *testing.T) {
	for raw, want := range map[string]int64{"2.45 GB": 2_450_000_000, "1.5 GiB": 1_610_612_736, "700MB": 700_000_000, "512 B": 512, "1 KiB": 1024} {
		if got, ok := ParseSize(raw, false); !ok || got != want {
			t.Errorf("ParseSize(%q) = %d, %v", raw, got, ok)
		}
	}
	if got, _ := ParseSize("1 GB", true); got != 1<<30 {
		t.Errorf("binary GB = %d", got)
	}
	if _, ok := ParseSize("lots", false); ok {
		t.Error("parsed nonsense")
	}
	if got := CleanMessage("\x0304,01red\x03 \x02bold\x02 \x1fu\x1f\x0f "); got != "red bold u" {
		t.Errorf("CleanMessage = %q", got)
	}
}

func TestParseMessage(t *testing.T) {
	m, err := ParseMessage("@time=2026-12-01T10:00:00.000Z;x=a\\sb :nick!u@h PRIVMSG #chan :hello world\r\n")
	if err != nil || m.Command != "PRIVMSG" || m.Nick() != "nick" || m.Param(0) != "#chan" || m.Trailing() != "hello world" || m.Tags["x"] != "a b" {
		t.Fatalf("%+v %v", m, err)
	}
	if at, ok := m.Time(); !ok || at.Year() != 2026 {
		t.Fatal("server-time tag")
	}
	if _, err := ParseMessage(":prefixonly"); err == nil {
		t.Fatal("accepted a line without command")
	}
	if sanitize("a\r\nQUIT") != "aQUIT" {
		t.Fatal("sanitize")
	}
}
