package transmission_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	hash          = "0123456789abcdef0123456789abcdef01234567"
	label         = "bonnyread-movies"
	sessionHeader = "X-Transmission-Session-Id"
	success       = `{"result":"success"}`
)

func newClient(t *testing.T, handler http.HandlerFunc, config transmission.Config) *transmission.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	config.URL = server.URL + config.URL
	client, err := transmission.New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestRPC(t *testing.T) {
	const magnet = "magnet:?xt=urn:btih:" + hash
	type exchange struct {
		method string
		args   string
		reply  string
	}
	exchanges := []exchange{
		{"session-get", `{"fields":["rpc-version","version"]}`, `{"rpc-version":17,"version":"4.0.6 (fixture)"}`},
		{"torrent-add", `{"filename":"` + magnet + `","labels":["` + label + `"],"download-dir":"/incoming","paused":true}`,
			`{"torrent-added":{"id":10,"name":"movie","hashString":"` + strings.ToUpper(hash) + `"}}`},
		{"torrent-add", `{"metainfo":"ZDQ6aW5mb2RlZQ==","labels":["` + label + `"],"download-dir":"/incoming","paused":false}`,
			`{"torrent-duplicate":{"id":10,"name":"movie","hashString":"` + hash + `"}}`},
		{"torrent-get", `{"fields":[
			"hashString","name","labels","downloadDir","status","error","percentDone",
			"metadataPercentComplete","leftUntilDone","downloadedEver","totalSize","sizeWhenDone",
			"rateDownload","rateUpload","eta","uploadRatio","secondsSeeding","activityDate","isPrivate","trackerStats"
		]}`, `{"torrents":[
			{
				"hashString":"` + hash + `","name":"movie","labels":["` + label + `","other"],
				"downloadDir":"/incoming","status":6,"error":0,"percentDone":1,"metadataPercentComplete":1,
				"leftUntilDone":0,"downloadedEver":100,"totalSize":200,"sizeWhenDone":100,
				"rateDownload":0,"rateUpload":50,"eta":-1,"uploadRatio":2.5,"secondsSeeding":333,
				"activityDate":123456789,"isPrivate":true,
				"trackerStats":[{"hasAnnounced":true,"lastAnnounceSucceeded":true,"seederCount":5,"leecherCount":3}]
			},
			{"hashString":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","labels":["bonnyread-movies-extra"],"status":0}
		]}`},
		{"torrent-get", `{"fields":["hashString","files","wanted"],"ids":["` + hash + `"]}`,
			`{"torrents":[{"hashString":"` + hash + `","files":[{"name":"movie/feature.mkv","length":100,"bytesCompleted":100},{"name":"movie/sample.mkv","length":20,"bytesCompleted":0}],"wanted":[1,0]}]}`},
		{"torrent-get", `{"fields":["hashString","files","wanted"],"ids":["` + hash + `"]}`,
			`{"torrents":[{"hashString":"` + hash + `","files":[{"name":"movie/feature.mkv","length":100,"bytesCompleted":100},{"name":"movie/sample.mkv","length":20,"bytesCompleted":0}],"wanted":[true,false]}]}`},
		{"torrent-set", `{"ids":["` + hash + `"],"files-unwanted":[0,1]}`, ""},
		{"torrent-set", `{"ids":["` + hash + `"],"labels":["` + label + `","seeding"]}`, ""},
		{"torrent-set", `{"ids":["` + hash + `"],"labels":[]}`, ""},
		{"torrent-stop", `{"ids":["` + hash + `"]}`, ""},
		{"torrent-start", `{"ids":["` + hash + `"]}`, ""},
		{"torrent-reannounce", `{"ids":["` + hash + `"]}`, ""},
		{"torrent-remove", `{"ids":["` + hash + `"],"delete-local-data":false}`, ""},
		{"torrent-remove", `{"ids":["` + hash + `"],"delete-local-data":true}`, ""},
		{"session-get", `{"fields":["alt-speed-enabled"]}`, `{"alt-speed-enabled":false}`},
		{"session-get", `{"fields":["download-dir"]}`, `{"download-dir":"/incoming"}`},
		{"free-space", `{"path":"/incoming"}`, `{"path":"/incoming","size-bytes":0}`},
	}

	var calls atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		index := int(calls.Add(1)) - 1
		if index >= len(exchanges) {
			t.Errorf("unexpected extra RPC request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expected := exchanges[index]
		user, secret, authorized := r.BasicAuth()
		if r.URL.Path != "/prefix/rpc" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			!authorized || user != "fixture" || secret != "password" {
			t.Error("unexpected RPC path, method, content type or credentials")
		}
		var req struct {
			Method string         `json:"method"`
			Args   map[string]any `json:"arguments"`
		}
		var args map[string]any
		if err := json.Unmarshal([]byte(expected.args), &args); err != nil {
			t.Error(err)
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != expected.method || !reflect.DeepEqual(req.Args, args) {
			t.Errorf("RPC request %d = %+v (%v), want %s %s", index, req, err, expected.method, expected.args)
		}
		if expected.reply == "" {
			fmt.Fprint(w, success)
		} else {
			fmt.Fprintf(w, `{"result":"success","arguments":%s}`, expected.reply)
		}
	}, transmission.Config{URL: "/prefix/rpc", User: "fixture", Secret: "password"})

	ctx := t.Context()
	if got, err := client.Version(ctx); got != "4.0.6 (fixture)" || err != nil {
		t.Fatalf("version = %q, %v", got, err)
	}
	for i, input := range []transmission.AddRequest{
		{URL: magnet, Category: label, SavePath: "/incoming", Paused: true},
		{File: []byte("d4:infodee"), Category: label, SavePath: "/incoming"},
	} {
		got, err := client.Add(ctx, input)
		if err != nil || got.Hash != hash || got.Duplicate != (i == 1) {
			t.Fatalf("add = %+v, %v", got, err)
		}
	}
	items, err := client.List(ctx, label, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("list = %+v, %v", items, err)
	}
	item := items[0]
	if item.Hash != hash || *item.Activity != transmission.Seeding || *item.Progress != 1 ||
		*item.Remaining != 0 || item.Downloaded != 100 || item.Size != 200 || item.Wanted != 100 ||
		item.Ratio != 2.5 || item.SeedingTime != 333 || !*item.Private || item.LastActivity != 123456789 ||
		len(item.Trackers) != 1 || item.Trackers[0].Seeders != 5 {
		t.Fatalf("torrent = %+v", item)
	}
	for range 2 {
		files, err := client.Files(ctx, strings.ToUpper(hash))
		if err != nil || len(files) != 2 || !files[0].Wanted || files[1].Index != 1 || files[1].Wanted ||
			files[0].Name != "movie/feature.mkv" || files[0].Size != 100 || files[0].Downloaded != 100 {
			t.Fatalf("files = %+v, %v", files, err)
		}
	}
	for _, err := range []error{
		client.Skip(ctx, hash, nil),
		client.Skip(ctx, hash, []int{0, 1}),
		client.SetLabels(ctx, hash, []string{label, "seeding"}),
		client.SetLabels(ctx, hash, nil),
		client.Stop(ctx, hash),
		client.Start(ctx, hash),
		client.Reannounce(ctx, hash),
		client.Remove(ctx, hash, false),
		client.Remove(ctx, hash, true),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if active, err := client.AltSpeedActive(ctx); active || err != nil {
		t.Fatalf("alt speed = %v, %v", active, err)
	}
	space, err := client.FreeSpace(ctx)
	if err != nil || space.DefaultSavePath != "/incoming" || space.Available == nil || *space.Available != 0 {
		t.Fatalf("space = %+v, %v", space, err)
	}
	if got := int(calls.Load()); got != len(exchanges) {
		t.Fatalf("calls = %d, want %d", got, len(exchanges))
	}
}

func TestSessionChallengeAndRotation(t *testing.T) {
	sessions := []string{"", "session-one", "session-one", "session-two", "session-two"}
	var calls atomic.Int32
	var mu sync.Mutex
	var lastBody []byte
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		index := int(calls.Add(1)) - 1
		body, err := io.ReadAll(r.Body)
		if index >= len(sessions) || err != nil {
			t.Errorf("unexpected request %d: %v", index, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/transmission/rpc" || r.Header.Get("Authorization") != "" ||
			r.Header.Get(sessionHeader) != sessions[index] {
			t.Errorf("unexpected route, credentials or session for request %d", index)
		}
		switch index {
		case 0, 2:
			lastBody = body
			w.Header().Set(sessionHeader, sessions[index+1])
			w.WriteHeader(http.StatusConflict)
		case 1, 3:
			if !bytes.Equal(body, lastBody) {
				t.Error("session retry changed the request payload")
			}
			fmt.Fprint(w, success)
		case 4:
			fmt.Fprint(w, success)
		}
	}, transmission.Config{})

	for _, action := range []func(context.Context, string) error{client.Start, client.Stop, client.Reannounce} {
		if err := action(t.Context(), hash); err != nil {
			t.Fatal(err)
		}
	}
	if got := int(calls.Load()); got != len(sessions) {
		t.Fatalf("requests = %d, want %d", got, len(sessions))
	}
}

func TestConcurrentSessionChallenges(t *testing.T) {
	const parallel = 8
	var challenges atomic.Int32
	var accepted atomic.Int32
	allChallenged := make(chan struct{})
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(sessionHeader) == "shared-session" {
			accepted.Add(1)
			fmt.Fprint(w, success)
			return
		}
		if challenges.Add(1) == parallel {
			close(allChallenged)
		}
		select {
		case <-allChallenged:
			w.Header().Set(sessionHeader, "shared-session")
			w.WriteHeader(http.StatusConflict)
		case <-r.Context().Done():
		}
	}, transmission.Config{})

	var group sync.WaitGroup
	for range parallel {
		group.Go(func() {
			if err := client.Start(t.Context(), hash); err != nil {
				t.Errorf("start = %v", err)
			}
		})
	}
	group.Wait()
	if err := client.Stop(t.Context(), hash); err != nil {
		t.Fatal(err)
	}
	if challenges.Load() != parallel || accepted.Load() != parallel+1 {
		t.Fatalf("challenges = %d, accepted = %d", challenges.Load(), accepted.Load())
	}
}

func TestRPCFailures(t *testing.T) {
	const echoed = "fixture-credential-from-server"
	for _, tc := range []struct {
		name     string
		status   int
		header   string
		body     string
		want     error
		attempts int32
	}{
		{"unauthorized", 401, "", echoed, transmission.ErrAuth, 1},
		{"forbidden", 403, "", echoed, transmission.ErrAuth, 1},
		{"session header missing", 409, "", echoed, transmission.ErrSession, 1},
		{"session challenge repeated", 409, "fixture-session", echoed, transmission.ErrSession, 2},
		{"timeout response", 408, "", echoed, transmission.ErrResponse, 1},
		{"server error", 500, "", echoed, transmission.ErrResponse, 1},
		{"RPC rejection", 200, "", `{"result":"` + echoed + `"}`, transmission.ErrRejected, 1},
		{"invalid JSON", 200, "", echoed, transmission.ErrResponse, 1},
		{"missing result", 200, "", `{"arguments":{}}`, transmission.ErrResponse, 1},
		{"trailing data", 200, "", success + echoed, transmission.ErrResponse, 1},
		{"oversized response", 200, "", strings.Repeat(" ", (8<<20)+1), httpx.ErrResponseTooLarge, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.header != "" {
					w.Header().Set(sessionHeader, tc.header)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}, transmission.Config{})
			err := client.Remove(t.Context(), hash, false)
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), echoed) || requests.Load() != tc.attempts {
				t.Fatalf("remove = %v after %d requests, want %v after %d", err, requests.Load(), tc.want, tc.attempts)
			}
		})
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
	}))
	t.Cleanup(target.Close)
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(sessionHeader) == "" {
			w.Header().Set(sessionHeader, "fixture-session")
			w.WriteHeader(http.StatusConflict)
			return
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}, transmission.Config{User: "fixture", Secret: "password"})
	if err := client.Start(t.Context(), hash); !errors.Is(err, transmission.ErrResponse) || redirected.Load() != 0 {
		t.Fatalf("start = %v, redirected = %d", err, redirected.Load())
	}
}

func TestVersionCompatibility(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    error
	}{
		{`{"rpc-version":17,"version":"4.0.0"}`, nil},
		{`{"rpc-version":16,"version":"3.0.0"}`, transmission.ErrVersion},
		{`{"rpc-version":18,"version":"4.1.0"}`, transmission.ErrVersion},
		{`{"version":"4.0.6"}`, transmission.ErrResponse},
	} {
		client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"result":"success","arguments":%s}`, tc.version)
		}, transmission.Config{})
		if err := client.Health(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("health for %s = %v, want %v", tc.version, err, tc.want)
		}
	}
}

func TestRejectsUnscopedWrites(t *testing.T) {
	var requests atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, success)
	}, transmission.Config{})
	ctx := t.Context()
	_, addURL := client.Add(ctx, transmission.AddRequest{
		URL: "https://fixture.invalid/file.torrent", Category: label, SavePath: "/incoming",
	})
	_, addPath := client.Add(ctx, transmission.AddRequest{
		File: []byte("d4:infodee"), Category: label, SavePath: "relative",
	})
	_, list := client.List(ctx, "", "recently-active")
	_, files := client.Files(ctx, "")
	for _, err := range []error{
		addURL, addPath, list, files, client.Remove(ctx, "", true), client.Skip(ctx, "", []int{0}),
		client.Skip(ctx, hash, []int{-1}), client.SetLabels(ctx, "", nil), client.Start(ctx, "recently-active"),
		client.Stop(ctx, ""), client.Reannounce(ctx, ""),
	} {
		if !errors.Is(err, transmission.ErrConfig) {
			t.Errorf("invalid operation = %v, want ErrConfig", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid operations made %d requests", requests.Load())
	}
}

func TestListAndFilesValidateResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"empty", `{"torrents":[]}`, nil},
		{"missing", `{}`, transmission.ErrResponse},
		{"null", `{"torrents":null}`, transmission.ErrResponse},
		{"wrong hash", `{"torrents":[{"hashString":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":0}]}`, transmission.ErrResponse},
		{"missing activity", `{"torrents":[{"hashString":"` + hash + `"}]}`, transmission.ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Args struct {
						IDs []string `json:"ids"`
					} `json:"arguments"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || !reflect.DeepEqual(input.Args.IDs, []string{hash}) {
					t.Errorf("hash scope = %v, %v", input.Args.IDs, err)
				}
				fmt.Fprintf(w, `{"result":"success","arguments":%s}`, tc.body)
			}, transmission.Config{})
			items, err := client.List(t.Context(), "", strings.ToUpper(hash))
			if !errors.Is(err, tc.want) || (err == nil && (items == nil || len(items) != 0)) {
				t.Errorf("list = %+v, %v, want %v", items, err, tc.want)
			}
			want := transmission.ErrResponse
			if tc.want == nil {
				want = transmission.ErrNotFound
			}
			if _, err := client.Files(t.Context(), hash); !errors.Is(err, want) {
				t.Errorf("files = %v, want %v", err, want)
			}
		})
	}
}

func TestConfigValidation(t *testing.T) {
	for _, config := range []transmission.Config{
		{URL: "ftp://host.invalid/transmission/rpc"},
		{URL: "http://user:secret@host.invalid"},
		{URL: "http://host.invalid/rpc?token=secret"},
		{URL: "http://host.invalid/rpc#"},
		{URL: "http://host.invalid/prefix/../rpc"},
		{URL: "http://host.invalid/prefix%2Frpc"},
		{URL: "http://host.invalid", Secret: "secret"},
		{URL: "http://host.invalid", User: "fixture"},
		{URL: "http://host.invalid", User: "fixture:", Secret: "secret"},
	} {
		if _, err := transmission.New(config); !errors.Is(err, transmission.ErrConfig) {
			t.Errorf("invalid config = %v, want ErrConfig", err)
		}
	}
}

func TestTransmissionClassification(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
		add    bool
	}{
		{"unavailable", 503, "", transmission.ErrResponse, false},
		{"unauthorised", 403, "", transmission.ErrAuth, false},
		{"gateway not found", 404, "", transmission.ErrResponse, false},
		{"torrent not found", 200, `{"result":"success","arguments":{"torrents":[]}}`, transmission.ErrNotFound, false},
		{"rejected", 200, `{"result":"invalid argument"}`, transmission.ErrRejected, false},
		{"unknown", 200, `{"result":"success","arguments":{}}`, transmission.ErrResponse, false},
		{"archive text is an RPC rejection", 200, `{"result":"password required to unpack"}`, transmission.ErrRejected, false},
		{"invalid metainfo", 200, `{"result":"invalid or corrupt torrent file"}`, transmission.ErrRejected, true},
		{"client configuration rejection is release-neutral", 200, `{"result":"download directory path is not absolute"}`, transmission.ErrResponse, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}, transmission.Config{})
			if tt.add {
				_, err := c.Add(t.Context(), transmission.AddRequest{File: []byte("fixture"), Category: label, SavePath: "/fixture"})
				if !errors.Is(err, tt.want) {
					t.Fatalf("add = %v, want %v", err, tt.want)
				}
				return
			}
			if _, err := c.Files(t.Context(), hash); !errors.Is(err, tt.want) {
				t.Fatalf("files = %v, want %v", err, tt.want)
			}
		})
	}
}
