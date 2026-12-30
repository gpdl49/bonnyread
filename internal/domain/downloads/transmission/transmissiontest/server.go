// Package transmissiontest provides a synthetic Transmission RPC v17 daemon
// for integration tests.
package transmissiontest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	Hash     = "0123456789abcdef0123456789abcdef01234567"
	Username = "test-downloader"
	Secret   = "synthetic-transmission-credential"

	sessionHeader = "X-Transmission-Session-Id"
)

// Torrent holds the torrent-get fields, keyed by their RPC names.
type Torrent map[string]any

type Server struct {
	*httptest.Server
	Root string

	mu          sync.Mutex
	session     int
	rpcVersion  int
	challenges  int
	adds        int
	removes     int
	dataRemoves int
	unscoped    int
	loseAdd     bool
	torrents    map[string]Torrent
}

func New(root string) *Server {
	s := &Server{Root: root, session: 1, rpcVersion: 17, torrents: map[string]Torrent{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// SetRPCVersion sets the version that session-get reports.
func (s *Server) SetRPCVersion(version int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rpcVersion = version
}

type Counts struct {
	Challenges, Adds, Removes, DataRemoves int
	// Unscoped counts torrent-get calls that listed every torrent.
	Unscoped int
}

func (s *Server) Counts() Counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Counts{Challenges: s.challenges, Adds: s.adds, Removes: s.removes, DataRemoves: s.dataRemoves, Unscoped: s.unscoped}
}

// RotateSession invalidates the current session ID, as a daemon restart does.
// It also ends an outage that LoseAddResponse started.
func (s *Server) RotateSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.session++
	s.loseAdd = false
}

// LoseAddResponse makes the daemon accept an add, drop the connection before
// it answers, and fail every listing until RotateSession.
func (s *Server) LoseAddResponse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseAdd = true
}

// Set adds or changes fields of one torrent.
func (s *Server) Set(hash string, fields Torrent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.torrents[hash] == nil {
		s.torrents[hash] = Torrent{"hashString": hash}
	}
	for name, value := range fields {
		s.torrents[hash][name] = value
	}
}

// Get returns one field of a torrent, or nil.
func (s *Server) Get(hash, field string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[hash][field]
}

func (s *Server) Present(hash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrents[hash] != nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if user, secret, _ := r.BasicAuth(); user != Username || secret != Secret {
		http.Error(w, Secret, http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/transmission/rpc" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	session := fmt.Sprintf("synthetic-session-%d", s.session)
	if r.Header.Get(sessionHeader) != session {
		s.challenges++
		w.Header().Set(sessionHeader, session)
		http.Error(w, "session", http.StatusConflict)
		return
	}
	var req struct {
		Method string `json:"method"`
		Args   struct {
			IDs      []string `json:"ids"`
			Fields   []string `json:"fields"`
			Filename string   `json:"filename"`
			Metainfo []byte   `json:"metainfo"`
			SavePath string   `json:"download-dir"`
			Path     string   `json:"path"`
			Labels   []string `json:"labels"`
			Unwanted []int    `json:"files-unwanted"`
			Delete   bool     `json:"delete-local-data"`
		} `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	switch req.Method {
	case "session-get":
		reply(w, map[string]any{"rpc-version": s.rpcVersion, "version": "4.0.6 (fixture)", "download-dir": s.Root})
	case "free-space":
		reply(w, map[string]any{"path": req.Args.Path, "size-bytes": 987654321})
	case "torrent-add":
		s.adds++
		if s.torrents[Hash] != nil {
			reply(w, map[string]any{"torrent-duplicate": map[string]any{"id": 1, "name": "movie.mp4", "hashString": Hash}})
			return
		}
		// A magnet starts without metadata and reports "not private".
		metadata := 1
		if strings.HasPrefix(req.Args.Filename, "magnet:") {
			metadata = 0
		}
		s.torrents[Hash] = Torrent{
			"hashString": Hash, "name": "movie.mp4", "labels": req.Args.Labels, "downloadDir": req.Args.SavePath,
			"status": 4, "error": 0, "percentDone": 0, "metadataPercentComplete": metadata, "leftUntilDone": 1 << 30,
			"totalSize": 1 << 30, "sizeWhenDone": 1 << 30, "uploadRatio": -1, "isPrivate": false, "trackerStats": []any{},
		}
		if s.loseAdd {
			panic(http.ErrAbortHandler)
		}
		reply(w, map[string]any{"torrent-added": map[string]any{"id": 1, "name": "movie.mp4", "hashString": Hash}})
	case "torrent-get":
		if s.loseAdd {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		if req.Args.IDs == nil {
			s.unscoped++
		}
		items := []Torrent{}
		for hash, torrent := range s.torrents {
			if req.Args.IDs != nil && !slices.Contains(req.Args.IDs, hash) {
				continue
			}
			item := Torrent{}
			for _, field := range req.Args.Fields {
				if value, ok := torrent[field]; ok {
					item[field] = value
				}
			}
			items = append(items, item)
		}
		reply(w, map[string]any{"torrents": items})
	case "torrent-start", "torrent-stop", "torrent-reannounce", "torrent-set":
		if len(req.Args.IDs) != 1 {
			http.Error(w, "unscoped torrent action", http.StatusBadRequest)
			return
		}
		if torrent := s.torrents[req.Args.IDs[0]]; torrent != nil {
			switch req.Method {
			case "torrent-start":
				torrent["status"] = 4
			case "torrent-stop":
				torrent["status"] = 0
			case "torrent-reannounce":
				torrent["reannounced"] = true
			case "torrent-set":
				if req.Args.Labels != nil {
					torrent["labels"] = req.Args.Labels
				}
				if wanted, ok := torrent["wanted"].([]int); ok {
					for _, index := range req.Args.Unwanted {
						if index >= 0 && index < len(wanted) {
							wanted[index] = 0
						}
					}
				}
			}
		}
		reply(w, map[string]any{})
	case "torrent-remove":
		if len(req.Args.IDs) != 1 {
			http.Error(w, "unscoped remove", http.StatusBadRequest)
			return
		}
		s.removes++
		torrent := s.torrents[req.Args.IDs[0]]
		if req.Args.Delete {
			s.dataRemoves++
			if torrent != nil {
				os.RemoveAll(filepath.Join(torrent["downloadDir"].(string), torrent["name"].(string)))
			}
		}
		delete(s.torrents, req.Args.IDs[0])
		reply(w, map[string]any{})
	default:
		fmt.Fprint(w, `{"result":"method name not recognized"}`)
	}
}

func reply(w http.ResponseWriter, args any) {
	json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": args})
}
