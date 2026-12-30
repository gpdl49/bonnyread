package qbittorrent

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQBittorrentClassification(t *testing.T) {
	for _, mode := range []AuthMode{Bearer, Qui} {
		t.Run(string(mode), func(t *testing.T) {
			for _, tt := range []struct {
				name   string
				status int
				body   string
				list   bool
				want   error
			}{
				{"unavailable", 503, "", false, ErrResponse},
				{"unauthorised read", 401, "", true, ErrAuth},
				{"unauthorised add reply", 401, "", false, ErrUnknown},
				{"gateway not found", 404, "", false, ErrResponse},
				{"torrent not found", 200, "[]", true, nil},
				{"invalid torrent", 415, "", false, ErrRejected},
				{"rejected", 200, "Fails.", false, ErrRejected},
				{"unknown", 200, "password required to unpack", false, ErrResponse},
			} {
				t.Run(tt.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(tt.status)
						fmt.Fprint(w, tt.body)
					}))
					t.Cleanup(server.Close)
					client, err := New(Config{URL: server.URL, Mode: mode, Secret: strings.Repeat("a", 64)})
					if err != nil {
						t.Fatal(err)
					}
					if tt.list {
						rows, err := client.List(t.Context(), "bonnyread", strings.Repeat("b", 40))
						if !errors.Is(err, tt.want) || len(rows) != 0 {
							t.Fatalf("list = %v, %v", rows, err)
						}
						return
					}
					err = client.Add(t.Context(), AddRequest{File: []byte("fixture"), Category: "bonnyread", SavePath: "/fixture"})
					if !errors.Is(err, tt.want) {
						t.Fatalf("add = %v, want %v", err, tt.want)
					}
				})
			}
		})
	}
}
