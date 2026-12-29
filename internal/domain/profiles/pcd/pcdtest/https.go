package pcdtest

import (
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
)

// Server serves a bare copy of a Repo over HTTPS with the real
// `git http-backend` (CGI), as the OPN-058 spike did (spike/pcdpush). The
// git CLI is used only on this remote side; bonnyread's side uses go-git.
// It needs git with git-http-backend; tests skip without it.
type Server struct {
	t    testing.TB
	root string
	Bare string
	URL  string
	// Token, when set, is required as basic auth x-access-token:<token>
	// for pushes, and for fetches too when Private is set.
	Token   string
	Private bool
	// Fault injection, as in the spike.
	DropPushResponse atomic.Bool // run receive-pack, then answer 502
	FailPushNoWrite  atomic.Bool // answer the push with 500 without running it
	FailListing      atomic.Bool // answer upload-pack (ls-remote, fetch) with 503
	// BeforePush runs before a push is handed to receive-pack.
	BeforePush func()
}

// Serve copies r into a bare repository and serves it. The server's
// certificate is trusted by the pcd package for the rest of the test.
func Serve(t testing.TB, r *Repo, token string, private bool) *Server {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	execPath, err := exec.Command(gitBin, "--exec-path").Output()
	if err != nil {
		t.Skip("git --exec-path failed")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not installed")
	}
	root := t.TempDir()
	s := &Server{t: t, root: root, Bare: filepath.Join(root, "db.git"), Token: token, Private: private}
	if err := os.WriteFile(filepath.Join(root, "gitconfig"), []byte("[receive]\n\tfsckObjects = true\n\tdenyNonFastForwards = true\n\tdenyDeletes = true\n[http]\n\treceivepack = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r != nil {
		s.git("", "clone", "-q", "--bare", r.dir, s.Bare)
	} else {
		s.git("", "init", "-q", "--bare", s.Bare)
	}
	h := &cgi.Handler{Path: backend, Env: []string{
		"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + root,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + filepath.Join(root, "gitconfig"),
	}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		push := strings.HasSuffix(req.URL.Path, "/git-receive-pack") || req.URL.Query().Get("service") == "git-receive-pack"
		if (push || s.Private) && s.Token != "" {
			u, p, ok := req.BasicAuth()
			if !ok || u != "x-access-token" || p != s.Token {
				w.Header().Set("WWW-Authenticate", `Basic realm="synthetic"`)
				http.Error(w, "auth required", http.StatusUnauthorized)
				return
			}
		}
		upload := strings.HasSuffix(req.URL.Path, "/git-upload-pack") || req.URL.Query().Get("service") == "git-upload-pack"
		pushPost := req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/git-receive-pack")
		switch {
		case upload && s.FailListing.Load():
			http.Error(w, "synthetic outage", http.StatusServiceUnavailable)
			return
		case pushPost && s.FailPushNoWrite.Load():
			http.Error(w, "synthetic failure before receive-pack", http.StatusInternalServerError)
			return
		case pushPost && s.BeforePush != nil:
			s.BeforePush()
		}
		if pushPost && s.DropPushResponse.Load() {
			h.ServeHTTP(httptest.NewRecorder(), req)
			http.Error(w, "synthetic lost response", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL + "/db.git"
	pcd.TrustCAForTests(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	t.Cleanup(func() { pcd.TrustCAForTests(nil) })
	return s
}

func (s *Server) git(dir string, args ...string) string {
	s.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+s.root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(s.root, "gitconfig"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Sync copies every ref of r into the served repository, as another
// publisher's push would.
func (s *Server) Sync(r *Repo) {
	s.t.Helper()
	s.git(s.Bare, "fetch", "-q", "--force", r.dir, "+refs/heads/*:refs/heads/*")
}

// Tip returns the served branch head.
func (s *Server) Tip(branch string) string {
	s.t.Helper()
	return s.git(s.Bare, "rev-parse", "refs/heads/"+branch)
}

// Show returns a file at a revision of the served repository.
func (s *Server) Show(rev, path string) string {
	s.t.Helper()
	return s.git(s.Bare, "show", rev+":"+path)
}

// Count returns the number of commits reachable from branch.
func (s *Server) Count(branch string) string {
	s.t.Helper()
	return s.git(s.Bare, "rev-list", "--count", "refs/heads/"+branch)
}

// Fsck runs a strict fsck on the served repository.
func (s *Server) Fsck() {
	s.t.Helper()
	s.git(s.Bare, "fsck", "--full", "--strict", "--no-dangling")
}
