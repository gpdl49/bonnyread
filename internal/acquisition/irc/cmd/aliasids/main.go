// Command aliasids refreshes testdata/upstream-ids.json: the definition ids
// of the pinned Prowlarr/Indexers and autobrr trees that the TrackerAlias
// check compares against (OPN-003). Prowlarr ids are file names from the
// Git tree listing. autobrr keys definitions by their identifier field, so
// the command reads the pinned commit tarball in memory and keeps only the
// identifiers of definitions with an irc block; no content is written.
//
//	go run ./internal/acquisition/irc/cmd/aliasids \
//	  -autobrr <commit>:<tree> -prowlarr <commit>:<tree>
package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

type source struct {
	Repo   string   `json:"repo"`
	Commit string   `json:"commit"`
	Tree   string   `json:"tree"`
	IDs    []string `json:"ids"`
	Note   string   `json:"note,omitempty"`
}

func main() {
	out := flag.String("o", "internal/acquisition/irc/testdata/upstream-ids.json", "output file")
	autobrr := flag.String("autobrr", "", "autobrr commit:tree of internal/indexer/definitions")
	prowlarr := flag.String("prowlarr", "", "Prowlarr/Indexers commit:tree of definitions/v11")
	flag.Parse()
	result := map[string]source{}
	commit, tree, ok := strings.Cut(*prowlarr, ":")
	if !ok {
		log.Fatal("-prowlarr needs commit:tree")
	}
	ids, err := list("Prowlarr/Indexers", tree, ".yml")
	if err != nil {
		log.Fatal(err)
	}
	result["prowlarr"] = source{Repo: "Prowlarr/Indexers", Commit: commit, Tree: tree, IDs: ids}
	if commit, tree, ok = strings.Cut(*autobrr, ":"); !ok {
		log.Fatal("-autobrr needs commit:tree")
	}
	if ids, err = identifiers(commit); err != nil {
		log.Fatal(err)
	}
	result["autobrr"] = source{Repo: "autobrr/autobrr", Commit: commit, Tree: tree, IDs: ids,
		Note: "identifiers of definitions with an irc block"}
	data, err := json.MarshalIndent(result, "", " ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		log.Fatal(err)
	}
}

var (
	identifierLine = regexp.MustCompile(`(?m)^identifier:\s*(\S+)`)
	ircBlock       = regexp.MustCompile(`(?m)^irc:`)
)

func identifiers(commit string) ([]string, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get("https://codeload.github.com/autobrr/autobrr/tar.gz/" + commit)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("autobrr tarball: HTTP %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var ids []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(h.Name, "/")
		dir, file := path.Split(rest)
		if dir != "internal/indexer/definitions/" || !strings.HasSuffix(file, ".yaml") {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return nil, err
		}
		if m := identifierLine.FindSubmatch(data); m != nil && ircBlock.Match(data) {
			ids = append(ids, string(m[1]))
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func list(repo, tree, ext string) ([]string, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(fmt.Sprintf("https://api.github.com/repos/%s/git/trees/%s", repo, tree))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", repo, resp.StatusCode)
	}
	var body struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
		} `json:"tree"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Truncated {
		return nil, fmt.Errorf("%s: tree listing truncated", repo)
	}
	var ids []string
	for _, e := range body.Tree {
		if strings.HasSuffix(e.Path, ext) {
			ids = append(ids, strings.TrimSuffix(e.Path, ext))
		}
	}
	slices.Sort(ids)
	return ids, nil
}
