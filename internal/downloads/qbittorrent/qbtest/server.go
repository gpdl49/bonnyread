// Package qbtest provides a synthetic qBittorrent WebAPI for integration tests.
package qbtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
)

const Hash = "0123456789012345678901234567890123456789"

type Add struct {
	URL, File, Category, SavePath, Automatic string
}

type Server struct {
	*httptest.Server
	Username, Secret string
	Mode             qbittorrent.AuthMode
	Root             string
	mu               sync.Mutex
	logins           int
	expired          bool
	category         bool
	add              Add
	adds, deletes    int
	dataDeletes      int
	torrent          *qbittorrent.Torrent
	private          *bool
	failList         bool
	listFailures     int
}

func New(root string, mode qbittorrent.AuthMode) *Server {
	s := &Server{Root: root, Mode: mode, Username: "test-downloader", Secret: "synthetic-qbt-credential"}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) Config() qbittorrent.Config {
	config := qbittorrent.Config{URL: s.URL, Mode: s.Mode, Secret: s.Secret}
	if s.Mode == qbittorrent.Cookie {
		config.User = s.Username
	}
	return config
}

func (s *Server) Counts() (logins, adds, deletes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins, s.adds, s.deletes
}

func (s *Server) LastAdd() Add {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add
}

func (s *Server) Expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expired = true
}

func (s *Server) SetState(state string, progress float64, remaining int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torrent.State, s.torrent.Progress, s.torrent.Remaining = state, &progress, &remaining
}

// SetSeeding sets the share ratio and the seconds spent seeding.
func (s *Server) SetSeeding(ratio float64, seconds int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torrent.Ratio, s.torrent.SeedingTime = ratio, seconds
}

// SetDownloaded sets the bytes downloaded so far.
func (s *Server) SetDownloaded(bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torrent.Downloaded = bytes
}

// SetPrivate sets the private flag reported for the current and later
// torrents. Nil models a client older than qBittorrent 5.0.
func (s *Server) SetPrivate(private *bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.private = private
	if s.torrent != nil {
		s.torrent.Private = private
	}
}

// Drop removes the torrent as if a user deleted it in the client.
func (s *Server) Drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torrent = nil
}

// FailList makes torrents/info answer with a server error.
func (s *Server) FailList(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failList = fail
}

// ListFailures counts torrents/info requests answered with an error.
func (s *Server) ListFailures() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listFailures
}

// Present reports whether the client still lists the torrent.
func (s *Server) Present() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.torrent != nil
}

// DataDeletes counts removals that asked the client to delete data.
func (s *Server) DataDeletes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataDeletes
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.Path
	if s.Mode == qbittorrent.Qui {
		path = strings.TrimPrefix(path, "/proxy/"+s.Secret)
	} else if s.Mode == qbittorrent.Bearer && r.Header.Get("Authorization") != "Bearer "+s.Secret {
		http.Error(w, s.Secret, http.StatusForbidden)
		return
	}
	if path == "/api/v2/auth/login" && s.Mode == qbittorrent.Cookie {
		if r.PostFormValue("username") != s.Username || r.PostFormValue("password") != s.Secret {
			fmt.Fprint(w, "Fails. "+s.Secret)
			return
		}
		s.logins++
		s.expired = false
		http.SetCookie(w, &http.Cookie{Name: "QBT_SID_8080", Value: fmt.Sprint(s.logins), Path: "/"})
		fmt.Fprint(w, "Ok.")
		return
	}
	if s.Mode == qbittorrent.Cookie {
		cookie, _ := r.Cookie("QBT_SID_8080")
		if s.expired || cookie == nil || cookie.Value != fmt.Sprint(s.logins) {
			http.Error(w, s.Secret, http.StatusForbidden)
			return
		}
	}
	switch path {
	case "/api/v2/app/webapiVersion":
		fmt.Fprint(w, "2.14.1")
	case "/api/v2/app/preferences":
		json.NewEncoder(w).Encode(map[string]string{"save_path": s.Root})
	case "/api/v2/sync/maindata":
		fmt.Fprint(w, `{"server_state":{"free_space_on_disk":987654321}}`)
	case "/api/v2/torrents/categories":
		if s.category {
			fmt.Fprint(w, `{"bonnyread-movies":{"name":"bonnyread-movies","savePath":""}}`)
		} else {
			fmt.Fprint(w, "{}")
		}
	case "/api/v2/torrents/createCategory":
		s.category = r.Method == http.MethodPost && r.PostFormValue("category") == qbittorrent.Category
		if !s.category {
			http.Error(w, "invalid category", http.StatusBadRequest)
		}
	case "/api/v2/torrents/add":
		if r.Method != http.MethodPost || r.ParseMultipartForm(1<<20) != nil {
			http.Error(w, "invalid add", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		s.add = Add{URL: r.FormValue("urls"), Category: r.FormValue("category"), SavePath: r.FormValue("savepath"), Automatic: r.FormValue("autoTMM")}
		if file, _, err := r.FormFile("torrents"); err == nil {
			data, _ := io.ReadAll(file)
			file.Close()
			s.add.File = string(data)
		}
		s.adds++
		s.torrent = &qbittorrent.Torrent{Hash: Hash, Category: s.add.Category, SavePath: s.add.SavePath,
			ContentPath: filepath.Join(s.add.SavePath, "movie.mp4"), State: "downloading", Private: s.private, Size: 1 << 30}
		if strings.HasPrefix(s.add.URL, "https://") {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"success_count":0,"pending_count":1,"failure_count":0,"added_torrent_ids":[]}`)
		} else {
			fmt.Fprint(w, "Ok.")
		}
	case "/api/v2/torrents/info":
		if s.failList {
			s.listFailures++
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		query := r.URL.Query()
		items := []qbittorrent.Torrent{}
		if s.torrent != nil && query.Get("category") == s.torrent.Category &&
			(query.Get("hashes") == "" || query.Get("hashes") == s.torrent.Hash) {
			items = append(items, *s.torrent)
		}
		json.NewEncoder(w).Encode(items)
	case "/api/v2/torrents/delete":
		data := r.PostFormValue("deleteFiles")
		if r.Method != http.MethodPost || (data != "false" && data != "true") || r.PostFormValue("hashes") != Hash {
			http.Error(w, "invalid delete", http.StatusBadRequest)
			return
		}
		s.deletes++
		// Like qBittorrent, deleting data removes the content path. A
		// library hardlink to the same inode survives.
		if data == "true" {
			s.dataDeletes++
			if s.torrent != nil {
				os.RemoveAll(s.torrent.ContentPath)
			}
		}
		s.torrent = nil
	default:
		http.NotFound(w, r)
	}
}
