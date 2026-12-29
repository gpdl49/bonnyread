package processing_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/processing"
)

func rule(id string, priority int, scope processing.Scope) processing.Rule {
	return processing.Rule{ID: id, Name: id, Enabled: true, Priority: priority, Scope: scope, TimeoutSeconds: 3600,
		OnTimeout: processing.TimeoutImportBlocked, OnFailed: processing.FailedImportBlocked}
}

func TestMatchPicksTheHighestPriorityEnabledRuleInScope(t *testing.T) {
	subject := processing.Subject{MediaKind: "movie", SlotIDs: []string{"slot-4k"}, IndexerID: "idx", ClientID: "qbit", Protocol: "torrent"}
	rules := []processing.Rule{
		rule("tv-only", 100, processing.Scope{MediaKinds: []string{"tv"}}),
		rule("any", 1, processing.Scope{}),
		rule("slot", 10, processing.Scope{SlotIDs: []string{"slot-hd", "slot-4k"}, Protocols: []string{"torrent"}}),
		{ID: "disabled", Name: "disabled", Priority: 1000},
	}
	got, ok := processing.Match(rules, subject)
	if !ok || got.ID != "slot" {
		t.Fatalf("matched %q, %v; want slot", got.ID, ok)
	}
	subject.Protocol = "usenet"
	if got, _ := processing.Match(rules, subject); got.ID != "any" {
		t.Fatalf("usenet matched %q; want any", got.ID)
	}
	if _, ok := processing.Match(nil, subject); ok {
		t.Fatal("no rule exists by default (DLD-075)")
	}
}

func TestValidate(t *testing.T) {
	good := rule("r", 0, processing.Scope{MediaKinds: []string{"movie"}})
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*processing.Rule){
		"name":      func(r *processing.Rule) { r.Name = " " },
		"timeout":   func(r *processing.Rule) { r.TimeoutSeconds = 1 },
		"onTimeout": func(r *processing.Rule) { r.OnTimeout = "retry" },
		"onFailed":  func(r *processing.Rule) { r.OnFailed = "import_unprocessed" },
		"kind":      func(r *processing.Rule) { r.Scope.MediaKinds = []string{"film"} },
		"protocol":  func(r *processing.Rule) { r.Scope.Protocols = []string{"ftp"} },
	} {
		bad := good
		mutate(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: invalid rule accepted", name)
		}
	}
}

func TestApplyAndResolve(t *testing.T) {
	files := []processing.File{{Path: "a.mkv", Result: processing.Pending}, {Path: "Subs/b.mkv", Result: processing.Pending}}
	partial, err := processing.Apply(files, processing.Callback{Files: []processing.FileResult{{Path: "a.mkv", Result: processing.Ready}}})
	if err != nil {
		t.Fatal(err)
	}
	if done, _ := processing.Resolved(partial); done {
		t.Fatal("one file is still pending")
	}
	added, err := processing.Apply(partial, processing.Callback{Files: []processing.FileResult{
		{Path: "Subs/b.mkv", Result: processing.Failed, Detail: "bad audio"},
		{Path: "a.en.srt", Result: processing.Ready},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if done, failed := processing.Resolved(added); !done || !failed || len(added) != 3 {
		t.Fatalf("done=%v failed=%v files=%v", done, failed, added)
	}
	whole, err := processing.Apply(files, processing.Callback{Result: processing.Ready})
	if err != nil {
		t.Fatal(err)
	}
	if done, failed := processing.Resolved(whole); !done || failed {
		t.Fatal("a whole-download ready resolves every file")
	}
	for name, callback := range map[string]processing.Callback{
		"empty":    {},
		"both":     {Result: processing.Ready, Files: []processing.FileResult{{Path: "a.mkv", Result: processing.Ready}}},
		"pending":  {Result: processing.Pending},
		"escape":   {Files: []processing.FileResult{{Path: "../etc/passwd", Result: processing.Ready}}},
		"absolute": {Files: []processing.FileResult{{Path: "/a.mkv", Result: processing.Ready}}},
	} {
		if _, err := processing.Apply(files, callback); !errors.Is(err, processing.ErrInvalidCallback) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDecisions(t *testing.T) {
	r := rule("r", 0, processing.Scope{})
	if d := r.Failure(); d.Phase != "import_blocked" || d.Detail != processing.DetailFailed {
		t.Fatalf("default on_failed = %+v", d)
	}
	if d := r.TimedOut(); d.Phase != "import_blocked" || d.Detail != processing.DetailTimeout {
		t.Fatalf("default on_timeout = %+v", d)
	}
	r.OnTimeout, r.OnFailed = processing.TimeoutImportUnprocessed, processing.FailedFail
	if d := r.TimedOut(); d.Phase != "importing" {
		t.Fatalf("import_unprocessed = %+v", d)
	}
	if d := r.Failure(); d.Phase != "failed" {
		t.Fatalf("fail = %+v", d)
	}
	r.OnTimeout = processing.TimeoutFail
	if d := r.TimedOut(); d.Phase != "failed" {
		t.Fatalf("fail = %+v", d)
	}
	if (processing.Rule{}).Timeout() != processing.DefaultTimeout {
		t.Fatal("default timeout is 6 h")
	}
}

func TestPopulateCopiesWithoutSharingTheSource(t *testing.T) {
	payload, workdir := t.TempDir(), filepath.Join(t.TempDir(), "work")
	source := filepath.Join(payload, "Movie.mkv")
	if err := os.WriteFile(source, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := processing.Populate(context.Background(), workdir, []processing.Source{{Path: source, Rel: "Movie.mkv", Class: "media"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Size != int64(len("original")) || files[0].Result != processing.Pending {
		t.Fatalf("files = %+v", files)
	}
	held := filepath.Join(workdir, "Movie.mkv")
	a, _ := os.Stat(source)
	b, _ := os.Stat(held)
	if os.SameFile(a, b) {
		t.Fatal("the working copy is a hardlink")
	}
	// The tool rewrites its copy; the client's copy must not change.
	if err := os.WriteFile(held, []byte("rewritten by the tool"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(source); string(data) != "original" {
		t.Fatalf("source changed: %q", data)
	}
	if _, err := processing.Populate(context.Background(), workdir, []processing.Source{{Path: source, Rel: "../x.mkv"}}); err == nil {
		t.Fatal("an escaping working path was accepted")
	}
}

func TestInventoryHoldsMediaFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Movie.mkv", "Movie.nfo", "Sub/x.srt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	classify := func(name string) string {
		if filepath.Ext(name) == ".mkv" {
			return "media"
		}
		return "extra"
	}
	files, err := processing.Inventory(dir, classify)
	if err != nil || len(files) != 1 || files[0].Path != "Movie.mkv" {
		t.Fatalf("files = %+v, %v", files, err)
	}
}
