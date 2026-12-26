// SPDX-License-Identifier: GPL-3.0-only
//
// Checks the BR-DISK rewrite against the pinned Radarr expression. See NOTICE.arr.md.
package movie

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

// radarrBRDISK is Radarr's BRDISKRegex at the pin, kept here only as the
// reference for isBRDisk. It backtracks heavily on long names.
var radarrBRDISK = compile(`^(?!.*\b((?<!HD[._ -]|HD)DVD|BDRip|720p|MKV|XviD|WMV|d3g|(BD)?REMUX|^(?=.*1080p)(?=.*HEVC)|[xh][-_. ]?26[45]|German.*[DM]L|((?<=\d{4}).*German.*([DM]L)?)(?=.*\b(AVC|HEVC|VC[-_. ]?1|MVC|MPEG[-_. ]?2)\b))\b)(((?=.*\b(Blu[-_. ]?ray|BD|HD[-_. ]?DVD)\b)(?=.*\b(AVC|HEVC|VC[-_. ]?1|MVC|MPEG[-_. ]?2|BDMV|ISO)\b))|^((?=.*\b(((?=.*\b((.*_)?COMPLETE.*|Dis[ck])\b)(?=.*(Blu[-_. ]?ray|HD[-_. ]?DVD)))|3D[-_. ]?BD|BR[-_. ]?DISK|Full[-_. ]?Blu[-_. ]?ray|^((?=.*((BD|UHD)[-_. ]?(25|50|66|100|ISO)))))))).*`)

// TestBRDiskMatchesRadarrExpression compares isBRDisk with the reference
// expression on short names assembled from the tokens each branch reads.
// A local run over 200,000 names plus both pinned Arr corpora found no
// difference.
func TestBRDiskMatchesRadarrExpression(t *testing.T) {
	tokens := []string{"Blu-ray", "BluRay", "Blu ray", "BD", "HD DVD", "HD.DVD", "HDDVD", "DVD", "dvd9",
		"AVC", "HEVC", "VC-1", "MVC", "MPEG-2", "ISO", "BDMV", "COMPLETE", "Complete ", "Disc", "Disk",
		"3D BD", "BR-DISK", "Full Blu-ray", "BD25", "BD-50", "UHD100", "German", "DL", "ML", "1080p",
		"720p", "x264", "h.265", "MKV", "REMUX", "2020", "1999", "Quill", "Harbor", "HD", ".", " ",
		"-", "(", ")", "x"}
	random := rand.New(rand.NewSource(1))
	names := []string{"", "Quill.Harbor.2020.1080p.Blu-ray.AVC", "Quill Harbor 2020 German DL 1080p BluRay AVC"}
	for range 20000 {
		var name strings.Builder
		for range 1 + random.Intn(7) {
			name.WriteString(tokens[random.Intn(len(tokens))])
			if random.Intn(2) == 0 {
				name.WriteByte('.')
			}
		}
		names = append(names, name.String())
	}
	for _, name := range names {
		input := []rune(name)
		m := matcher{}
		want := m.find(radarrBRDISK, input) != nil
		if got := m.isBRDisk(input); m.err != nil || got != want {
			t.Errorf("%q: isBRDisk = %v, Radarr = %v (err %v)", name, got, want, m.err)
		}
	}
}

func TestBRDiskStaysLinear(t *testing.T) {
	for _, name := range []string{
		"[" + strings.Repeat("[a", 2000),
		"A" + strings.Repeat(".Extended.Cut", 300),
		"A" + strings.Repeat(".German", 580),
		"Title.2024.1080p." + strings.Repeat("LONG-", 810),
	} {
		m := matcher{}
		start := time.Now()
		m.isBRDisk([]rune(name))
		if m.err != nil {
			t.Fatalf("%.20q: %v after %v", name, m.err, time.Since(start))
		}
	}
}

// TestGermanRemuxMatchesRadarrExpression compares isGermanRemux with the
// Radarr expression it replaces on short names assembled from its tokens.
func TestGermanRemuxMatchesRadarrExpression(t *testing.T) {
	radarr := compile(`((?<=\d{4}).*German.*([DM]L)?)(?=.*\b(AVC|HEVC|VC[_. -]?1|MVC|MPEG[_. -]?2))(?=.*Blu-?ray)`)
	tokens := []string{"2020", "20", "20p", "German", "german", "DL", "ML", "AVC", "AVCHD", "xAVC", "HEVC",
		"VC-1", "VC 1", "MVC", "MPEG2", "Blu-ray", "BluRay", "Blu ray", "Quill", ".", " ", "-", "_", "\n"}
	random := rand.New(rand.NewSource(1))
	matches := 0
	for range 20000 {
		var name strings.Builder
		for range 1 + random.Intn(10) {
			name.WriteString(tokens[random.Intn(len(tokens))])
		}
		input := []rune(name.String())
		m := matcher{}
		want := m.find(radarr, input) != nil
		if got := m.isGermanRemux(input); m.err != nil || got != want {
			t.Fatalf("%q: isGermanRemux = %v, Radarr = %v (err %v)", name.String(), got, want, m.err)
		}
		if want {
			matches++
		}
	}
	if matches == 0 {
		t.Fatal("no generated name matched")
	}
}
