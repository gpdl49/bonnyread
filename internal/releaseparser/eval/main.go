// Command eval reports exploratory agreement for stock rls on Bonnyread's
// validated corpora. Its module is independent of the application dependency graph.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/releaseparser"
	"github.com/moistari/rls"
)

func main() {
	directory := flag.String("corpus", "../../../testdata/release-parser", "directory containing provenance.json, movie.json and tv.json")
	provenancePath := flag.String("provenance", "", "explicit provenance file (requires -files)")
	files := flag.String("files", "", "comma-separated corpus paths (requires -provenance)")
	flag.Parse()

	var err error
	if *provenancePath != "" || *files != "" {
		if *provenancePath == "" || *files == "" {
			log.Fatal("-provenance and -files must be supplied together")
		}
		err = runFiles(*provenancePath, strings.Split(*files, ","), os.Stdout)
	} else {
		err = run(*directory, os.Stdout)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func run(directory string, output io.Writer) error {
	return runFiles(filepath.Join(directory, "provenance.json"), []string{
		filepath.Join(directory, "movie.json"), filepath.Join(directory, "tv.json"),
	}, output)
}

func runFiles(provenancePath string, paths []string, output io.Writer) error {
	if len(paths) == 0 {
		return fmt.Errorf("at least one corpus path is required")
	}
	provenance, err := load(provenancePath, releaseparser.LoadProvenance)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	for _, path := range paths {
		corpus, err := load(path, func(reader io.Reader) (releaseparser.Corpus, error) {
			return releaseparser.LoadCorpus(reader, provenance)
		})
		if err != nil {
			return err
		}
		for _, fixture := range corpus.Cases {
			stockRLS(fixture.Title, fixture.Hints)
		}
		if err := encoder.Encode(releaseparser.Evaluate(corpus, stockRLS)); err != nil {
			return err
		}
	}
	return nil
}

func load[T any](path string, decode func(io.Reader) (T, error)) (T, error) {
	var zero T
	file, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer file.Close()
	value, err := decode(file)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", path, err)
	}
	return value, nil
}

func stockRLS(title string, _ releaseparser.Hints) (releaseparser.Facts, error) {
	parsed := rls.ParseString(title)
	structure := releaseparser.Axes{
		"title": observation(textOrNil(parsed.Title)),
	}
	if parsed.Year != 0 {
		structure["year"] = observation(parsed.Year)
	}
	if parsed.Series > 0 {
		structure["seasons"] = observation([]int{parsed.Series})
	}
	if parsed.Episode > 0 {
		structure["episodes"] = observation([]int{parsed.Episode})
	}
	if parsed.Year != 0 && parsed.Month != 0 && parsed.Day != 0 {
		structure["air_date"] = observation(fmt.Sprintf("%04d-%02d-%02d", parsed.Year, parsed.Month, parsed.Day))
	}

	source, modifier := sourceAndModifier(parsed.Source, parsed.Other)
	attributes := releaseparser.Axes{
		"source":   observation(textOrNil(source)),
		"modifier": observation(modifier),
		"group":    observation(textOrNil(parsed.Group)),
		"hash":     observation(textOrNil(parsed.Sum)),
		"language": observation(languageCodes(parsed.Language)),
	}
	if revision, ok := projectedRevision(parsed.Version, parsed.Other); ok {
		attributes["revision"] = observation(revision)
	}
	if pixels, err := strconv.Atoi(strings.TrimSuffix(parsed.Resolution, "p")); err == nil {
		attributes["resolution"] = observation(pixels)
	}
	if len(parsed.Codec) == 1 {
		codec := token(parsed.Codec[0])
		switch codec {
		case "avc", "x264":
			codec = "h264"
		case "hevc", "x265":
			codec = "h265"
		}
		attributes["codec"] = observation(codec)
	}
	var hdr []string
	for _, name := range parsed.HDR {
		normalized := token(name)
		if normalized == "dv" || normalized == "dolbyvision" {
			normalized = "dolby_vision"
		}
		hdr = append(hdr, normalized)
	}
	attributes["hdr"] = observation(hdr)

	// Stock rls exposes one season and one episode. Leave the axes that
	// require additional grammar or semantic inference out of this baseline.
	return releaseparser.Facts{Structure: structure, Attributes: attributes}, nil
}

func sourceAndModifier(raw string, other []string) (string, string) {
	source, modifier := token(raw), "none"
	switch source {
	case "uhdbluray":
		source = "bluray"
	case "dvdrip":
		source = "dvd"
	case "ts":
		source = "telesync"
	case "dvdscr":
		source, modifier = "dvd", "screener"
	}
	for _, tag := range other {
		if strings.EqualFold(tag, "REMUX") {
			modifier = "remux"
		}
	}
	return source, modifier
}

var isoCodes = map[string]string{
	"arabic": "ar", "bulgarian": "bg", "catalan": "ca", "chinese": "zh",
	"croatian": "hr", "czech": "cs", "danish": "da", "dutch": "nl",
	"english": "en", "estonian": "et", "finnish": "fi", "french": "fr",
	"german": "de", "greek": "el", "hebrew": "he", "hindi": "hi",
	"hungarian": "hu", "icelandic": "is", "indonesian": "id", "italian": "it",
	"japanese": "ja", "korean": "ko", "latvian": "lv", "lithuanian": "lt",
	"norwegian": "no", "persian": "fa", "polish": "pl", "portuguese": "pt",
	"romanian": "ro", "russian": "ru", "serbian": "sr", "slovak": "sk",
	"slovenian": "sl", "spanish": "es", "swedish": "sv", "tamil": "ta",
	"telugu": "te", "thai": "th", "turkish": "tr", "ukrainian": "uk",
	"vietnamese": "vi", "unknown": "Unknown",
}

func languageCodes(names []string) []string {
	var languages []string
	for _, name := range names {
		key := strings.ToLower(name)
		if code, ok := isoCodes[key]; ok {
			key = code
		}
		languages = append(languages, key)
	}
	return languages
}

type releaseRevision struct {
	Real     int  `json:"real"`
	Version  int  `json:"version"`
	IsRepack bool `json:"is_repack"`
}

func projectedRevision(version string, other []string) (releaseRevision, bool) {
	revision := releaseRevision{Version: 1}
	if version != "" {
		number, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(version), "v"))
		if err != nil || number < 1 {
			return releaseRevision{}, false
		}
		revision.Version = number
	}
	for _, tag := range other {
		switch token(tag) {
		case "proper":
			revision.Version = max(2, revision.Version)
		case "repack":
			revision.Version = max(2, revision.Version)
			revision.IsRepack = true
		case "realproper":
			revision.Version = max(2, revision.Version)
			revision.Real = 1
		}
	}
	return revision, true
}

func observation(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // All projections above use JSON-encodable types.
	}
	return raw
}

func textOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func token(value string) string {
	value = strings.ReplaceAll(value, "-", "")
	value = strings.ReplaceAll(value, ".", "")
	return strings.ToLower(strings.ReplaceAll(value, " ", ""))
}
