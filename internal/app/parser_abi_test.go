package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/plugins"
)

func TestPluginParserABI(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "hostguest.wasm")
	cmd := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildmode=c-shared", "-o", path, ".")
	cmd.Dir = "../platform/plugins/testdata/hostguest"
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=mod")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build host guest: %v\n%s", err, output)
	}
	wasm, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	host, err := plugins.NewHost(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	engine := arr.Engine{}
	app := App{releaseParser: engine}
	plugin, err := host.Load(ctx, wasm, plugins.Config{Env: &plugins.Env{ParseRelease: app.pluginParseRelease}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close(context.Background()) })
	instance, err := plugin.NewInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Close(context.Background()) })
	for _, test := range []struct {
		kind, title string
	}{
		{"tv", "Harbor.Signal.S02E03.1080p.WEB-DL.x264-QUAY"},
		{"", "Harbor.Signal.S02.1080p.WEB-DL.x264-QUAY"},
		{"tv", "YAUQ-462x.LD-BEW.p0801.30E20S.langiS.robraH.mkv"},
		{"movie", "Brass.Orchard.2011.1080p.BluRay.x264-QUAY"},
		{"movie", ""},
		{"music", "Brass Orchard"},
	} {
		t.Run(test.kind+"/"+test.title, func(t *testing.T) {
			input, err := json.Marshal(map[string]any{"op": "parse_raw", "args": map[string]string{"kind": test.kind, "title": test.title}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := instance.Call(t.Context(), "bonny_host", input)
			var want any
			var parseErr error
			switch test.kind {
			case "tv", "":
				want, parseErr = engine.ParseTV(test.title)
			case "movie":
				want, parseErr = engine.ParseMovie(test.title)
			default:
				var guestErr *plugins.GuestError
				if !errors.As(err, &guestErr) || guestErr.Message != "host parse_release: kind must be tv or movie" {
					t.Fatalf("invalid kind: %v", err)
				}
				return
			}
			if err != nil || parseErr != nil {
				t.Fatalf("guest parse error = %v, direct parse error = %v", err, parseErr)
			}
			wantJSON, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, wantJSON) {
				t.Fatalf("WASM JSON = %s, want %s", got, wantJSON)
			}
		})
	}
}

func TestPcdFormatFactsUsesAppParser(t *testing.T) {
	app := openIdentityApp(t, nil).core
	if app.store.PcdFormatFacts == nil {
		t.Fatal("PCD materialisation has no parser projection")
	}
	for _, test := range []struct {
		domain, title, resolution string
	}{
		{"movie", "Brass.Orchard.2011.1080p.BluRay.x264-QUAY", "1080p"},
		{"tv", "Harbor.Signal.S02.2160p.WEB-DL.HEVC-QUAY", "2160p"},
		{"tv", "Harbor Signal 720p HDTV x264-QUAY", "720p"},
	} {
		facts, err := app.store.PcdFormatFacts(test.domain, test.title)
		if err != nil || !facts.Resolution.Known || facts.Resolution.Value != test.resolution {
			t.Errorf("%s %q: resolution = %+v, error = %v", test.domain, test.title, facts.Resolution, err)
		}
	}
}
