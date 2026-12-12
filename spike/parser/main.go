package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"time"
)

type fixture struct {
	App, File, Method, Title string
	Line                     int
	Expected                 map[string]json.RawMessage
}

type subject struct {
	name  string
	parse func(string, string) fields
}

var subjects = []subject{
	{"cascade sample", cascadeSample},
	{"rls", func(title, app string) fields { return rlsSample(title, app, false) }},
	{"hybrid sample", func(title, app string) fields { return rlsSample(title, app, true) }},
}

var axes = []string{
	"structure", "source", "resolution", "modifier", "codec", "hdr",
	"language", "group", "revision", "edition", "hash", "hardcoded_subs", "combined",
}

func axis(field string) string {
	switch field {
	case "title", "year", "season", "episodes", "absolute", "date", "daily_part", "pack", "rejected", "imdb_id", "tmdb_id":
		return "structure"
	case "language_count":
		return "language"
	case "repack", "version", "real":
		return "revision"
	default:
		return field
	}
}

func contains(list []string, value string) bool {
	return slices.Contains(list, value)
}

func decode[T any](data json.RawMessage) T {
	var decoded T
	if err := json.Unmarshal(data, &decoded); err != nil {
		panic(err)
	}
	return decoded
}

func agrees(field string, expected json.RawMessage, got fields, control bool) bool {
	if field == "language_count" {
		return decode[int](expected) == len(got["language"].([]string))
	}
	value, implemented := got[field]
	if !implemented {
		return false
	}
	switch value := value.(type) {
	case string:
		return value == decode[string](expected)
	case bool:
		return value == decode[bool](expected)
	case int:
		return value == decode[int](expected)
	case []int:
		want := decode[[]int](expected)
		sorted := slices.Clone(value)
		slices.Sort(want)
		slices.Sort(sorted)
		return slices.Equal(sorted, want)
	case []string:
		want := decode[[]string](expected)
		if field == "language" && !control {
			for _, item := range want {
				if canonicalLanguage(item) == "unknown" {
					if len(value) != 0 {
						return false
					}
				} else if !contains(value, canonicalLanguage(item)) {
					return false
				}
			}
			return true
		}
		for i := range want {
			want[i] = tag(want[i])
		}
		sorted := slices.Clone(value)
		slices.Sort(want)
		slices.Sort(sorted)
		return slices.Equal(sorted, want)
	default:
		panic(fmt.Sprintf("unsupported result type %T for %s", value, field))
	}
}

type tally struct{ pass, total int }

func readFixtures(path string) []fixture {
	file, err := os.Open(path)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	var result []fixture
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		c := decode[fixture](scanner.Bytes())
		if c.App != "sonarr" && c.App != "radarr" && c.App != "control" {
			panic("unknown corpus: " + c.App)
		}
		if len(c.Expected) == 0 {
			panic("fixture without expectations")
		}
		result = append(result, c)
	}
	if err := scanner.Err(); err != nil {
		panic(err)
	}
	if len(result) == 0 {
		panic("empty corpus: " + path)
	}
	return result
}

func score(fixtures []fixture, parser subject, repeats int, misses *json.Encoder) {
	counts := make(map[string]tally)
	durations := make([]time.Duration, 0, len(fixtures)*repeats)
	for _, c := range fixtures {
		control := c.App == "control"
		parse := func() fields { return parser.parse(c.Title, c.App) }
		got := parse() // Warmup and scoring run outside the timed loop.
		for i := 0; i < repeats; i++ {
			start := time.Now()
			parse()
			durations = append(durations, time.Since(start))
		}
		passed := map[string]bool{"combined": true}
		for field, want := range c.Expected {
			key := axis(field)
			if !contains(axes, key) {
				panic("unknown scoring axis: " + key)
			}
			if _, present := passed[key]; !present {
				passed[key] = true
			}
			if !agrees(field, want, got, control) {
				passed[key], passed["combined"] = false, false
				if misses != nil {
					if err := misses.Encode(map[string]any{
						"parser": parser.name, "app": c.App, "file": c.File, "line": c.Line,
						"method": c.Method, "field": field, "expected": want, "actual": got[field],
					}); err != nil {
						panic(err)
					}
				}
			}
		}
		for key, pass := range passed {
			n := counts[key]
			n.total++
			if pass {
				n.pass++
			}
			counts[key] = n
		}
	}
	for _, key := range axes {
		n := counts[key]
		if n.total == 0 {
			fmt.Printf("  %-11s unmeasured\n", key)
		} else {
			fmt.Printf("  %-11s %4d/%-4d %6.2f%%\n", key, n.pass, n.total, 100*float64(n.pass)/float64(n.total))
		}
	}
	slices.Sort(durations)
	quantile := func(q float64) time.Duration {
		return durations[int(math.Ceil(float64(len(durations))*q))-1]
	}
	fmt.Printf("  latency     p50 %s, p99 %s (n=%d)\n", quantile(.50), quantile(.99), len(durations))
}

func main() {
	repeats := flag.Int("repeats", 20, "latency samples per case")
	missPath := flag.String("misses", "", "optional local JSONL assertion failures")
	flag.Parse()
	if flag.NArg() == 0 || *repeats < 1 {
		fmt.Fprintln(os.Stderr, "usage: go run . [-repeats N] [-misses path] corpus.jsonl [control.jsonl]")
		os.Exit(2)
	}
	corpora := make(map[string][]fixture)
	for _, path := range flag.Args() {
		for _, c := range readFixtures(path) {
			corpora[c.App] = append(corpora[c.App], c)
		}
	}
	var misses *json.Encoder
	if *missPath != "" {
		file, err := os.Create(*missPath)
		if err != nil {
			panic(err)
		}
		defer file.Close()
		misses = json.NewEncoder(file)
	}
	fmt.Printf("%s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	for _, app := range []string{"sonarr", "radarr", "control"} {
		cases := corpora[app]
		if len(cases) == 0 {
			continue
		}
		for _, parser := range subjects {
			fmt.Printf("%s / %s (%d cases)\n", app, parser.name, len(cases))
			score(cases, parser, *repeats, misses)
		}
	}
}
