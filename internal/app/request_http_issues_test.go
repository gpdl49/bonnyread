package app_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// Issues on library Titles (DOM-112 to DOM-116): scope by media kind and
// reporter, comments, resolve and reopen with issue:update, events without
// message text, and removal with the Title.
func TestIssuesOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testIssuesOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testIssuesOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testIssuesOverHTTP(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	owner := s.login("owner")
	alice := s.user(owner, "alice", "requester", "")
	bob := s.user(owner, "bob", "requester", "")
	dave := s.user(owner, "dave", "member", "")
	carol := s.user(owner, "carol", "viewer", "")
	mod := s.user(owner, "mod", "manager", "")

	now := time.Now().UTC()
	s.exec("INSERT INTO titles (created_at, updated_at, kind, media_kind, series_type, include_specials, entity_id) VALUES (?, ?, 'series', 'tv', 'standard', false, ?)", now, now, s.series[0][0])
	var titleID, otherTitle, episode string
	s.must(s.db.QueryRowContext(s.Context(), "SELECT CAST(id AS TEXT) FROM titles WHERE entity_id = "+s.series[0][0]).Scan(&titleID))
	s.exec("INSERT INTO titles (created_at, updated_at, kind, media_kind, series_type, include_specials, entity_id) VALUES (?, ?, 'series', 'tv', 'standard', false, ?)", now, now, s.series[1][0])
	s.must(s.db.QueryRowContext(s.Context(), "SELECT CAST(id AS TEXT) FROM titles WHERE entity_id = "+s.series[1][0]).Scan(&otherTitle))
	s.must(s.db.QueryRowContext(s.Context(), "SELECT CAST(MIN(id) AS TEXT) FROM items WHERE container_id = "+s.series[0][1]).Scan(&episode))

	// Series responses name their library Title, so the issue form can sit on
	// the series page.
	var details gen.TVSeriesDetails
	s.must(json.Unmarshal(s.send(owner, "GET", "/api/v1/tv/series/"+s.series[0][0], "").body, &details))
	if details.Series.TitleId == nil || *details.Series.TitleId != titleID {
		t.Fatalf("series details title: %+v", details.Series)
	}
	var listed gen.TVSeriesList
	s.must(json.Unmarshal(s.send(owner, "GET", "/api/v1/tv/series", "").body, &listed))
	titled := map[string]string{}
	for _, series := range listed.Items {
		if series.TitleId != nil {
			titled[series.Id] = *series.TitleId
		}
	}
	if titled[s.series[0][0]] != titleID || titled[s.series[1][0]] != otherTitle {
		t.Fatalf("series list titles: %v", titled)
	}

	issueOf := func(res reply, status int) gen.Issue {
		t.Helper()
		if res.StatusCode != status {
			t.Fatalf("got %d, want %d: %s", res.StatusCode, status, res.body)
		}
		var out gen.Issue
		s.must(json.Unmarshal(res.body, &out))
		return out
	}
	page := func(who caller, query string) gen.IssuePage {
		t.Helper()
		res := s.send(who, "GET", "/api/v1/issues"+query, "")
		if res.StatusCode != 200 {
			t.Fatalf("list: %d %s", res.StatusCode, res.body)
		}
		var out gen.IssuePage
		s.must(json.Unmarshal(res.body, &out))
		return out
	}

	// A requester reports a problem with one episode of a library series.
	const secret = "the audio drifts after the opening credits"
	res := s.send(alice, "POST", "/api/v1/issues", `{"titleId":"`+titleID+`","itemId":"`+episode+`","kind":"audio","message":"`+secret+`"}`)
	created := issueOf(res, 201)
	if created.Status != gen.IssueStatusIssueOpen || created.ReportedBy != alice.id || created.TitleName != "Series 0" ||
		created.EpisodeNumber == nil || *created.EpisodeNumber != 1 || created.SeasonNumber == nil || *created.SeasonNumber != 1 ||
		!strings.HasSuffix(res.Header.Get("Location"), "/api/v1/issues/"+created.Id) {
		t.Fatalf("created issue: %+v %s", created, res.Header.Get("Location"))
	}
	s.fails(s.send(carol, "POST", "/api/v1/issues", `{"titleId":"`+titleID+`","kind":"video","message":"x"}`), 403, "forbidden")
	s.fails(s.send(alice, "POST", "/api/v1/issues", `{"titleId":"`+titleID+`","entityId":"`+s.series[1][1]+`","kind":"video","message":"x"}`), 422, "validation_failed")
	s.fails(s.send(alice, "POST", "/api/v1/issues", `{"titleId":"`+titleID+`","kind":"video","message":"   "}`), 422, "validation_failed")
	s.fails(s.send(alice, "POST", "/api/v1/issues", `{"titleId":"999999","kind":"video","message":"x"}`), 404, "not_found")

	// Ownership: another requester cannot see it; a member sees every issue.
	s.fails(s.send(bob, "GET", "/api/v1/issues/"+created.Id, ""), 404, "not_found")
	if got := page(bob, ""); len(got.Items) != 0 {
		t.Fatalf("bob sees %d issues", len(got.Items))
	}
	if got := page(dave, ""); len(got.Items) != 1 || got.Items[0].Id != created.Id {
		t.Fatalf("member list: %+v", got)
	}
	second := issueOf(s.send(bob, "POST", "/api/v1/issues", `{"titleId":"`+otherTitle+`","entityId":"`+s.series[1][2]+`","kind":"subtitles","message":"missing"}`), 201)
	if second.SeasonNumber == nil || *second.SeasonNumber != 2 {
		t.Fatalf("season issue: %+v", second)
	}

	// Anyone who may read an issue may comment on it.
	comment := s.send(alice, "POST", "/api/v1/issues/"+created.Id+"/comments", `{"message":"still there"}`)
	if comment.StatusCode != 201 {
		t.Fatalf("comment: %d %s", comment.StatusCode, comment.body)
	}
	s.fails(s.send(bob, "POST", "/api/v1/issues/"+created.Id+"/comments", `{"message":"hi"}`), 404, "not_found")
	if res := s.send(mod, "POST", "/api/v1/issues/"+created.Id+"/comments", `{"message":"looking"}`); res.StatusCode != 201 {
		t.Fatalf("mod comment: %d %s", res.StatusCode, res.body)
	}
	var comments gen.IssueCommentList
	s.must(json.Unmarshal(s.send(alice, "GET", "/api/v1/issues/"+created.Id+"/comments", "").body, &comments))
	if len(comments.Items) != 2 || comments.Items[0].Message != "still there" || comments.Items[1].AuthorName == nil || *comments.Items[1].AuthorName != "mod" {
		t.Fatalf("comments: %+v", comments)
	}

	// Resolving needs issue:update; the reporter may read but not resolve.
	s.fails(s.send(alice, "POST", "/api/v1/issues/"+created.Id+"/resolve", ""), 403, "forbidden")
	resolved := issueOf(s.send(mod, "POST", "/api/v1/issues/"+created.Id+"/resolve", ""), 200)
	if resolved.Status != gen.IssueStatusIssueResolved || resolved.ResolvedBy == nil || *resolved.ResolvedBy != mod.id || resolved.ResolvedAt == nil || resolved.CommentCount != 2 {
		t.Fatalf("resolved: %+v", resolved)
	}
	s.fails(s.send(mod, "POST", "/api/v1/issues/"+created.Id+"/resolve", ""), 409, "conflict")
	if got := page(mod, "?status=open"); len(got.Items) != 1 || got.Items[0].Id != second.Id {
		t.Fatalf("open issues: %+v", got)
	}
	reopened := issueOf(s.send(mod, "POST", "/api/v1/issues/"+created.Id+"/reopen", ""), 200)
	if reopened.Status != gen.IssueStatusIssueOpen || reopened.ResolvedBy != nil {
		t.Fatalf("reopened: %+v", reopened)
	}

	// Pages are newest first and the cursor belongs to its filter.
	first := page(mod, "?limit=1")
	next, err := first.NextCursor.Get()
	if len(first.Items) != 1 || first.Items[0].Id != second.Id || err != nil {
		t.Fatalf("first page: %+v", first)
	}
	if rest := page(mod, "?limit=1&cursor="+next); len(rest.Items) != 1 || rest.Items[0].Id != created.Id || rest.NextCursor.IsSpecified() && !rest.NextCursor.IsNull() {
		t.Fatalf("second page: %+v", rest)
	}
	s.fails(s.send(mod, "GET", "/api/v1/issues?status=open&cursor="+next, ""), 400, "cursor_mismatch")

	// Every change published an event, and none carries message text.
	for kind, want := range map[string]int{"issue.created": 2, "issue.commented": 2, "issue.resolved": 1, "issue.reopened": 1} {
		if n := s.count("SELECT COUNT(*) FROM events WHERE type = ?", kind); n != want {
			t.Fatalf("%s events = %d, want %d", kind, n, want)
		}
	}
	if n := s.count("SELECT COUNT(*) FROM events WHERE type LIKE 'issue.%' AND CAST(data AS TEXT) LIKE ?", "%"+secret+"%"); n != 0 {
		t.Fatal("an issue event carries the message")
	}
	if n := s.count("SELECT COUNT(*) FROM audit_events WHERE target_type = 'issue'"); n < 6 {
		t.Fatalf("issue audits = %d", n)
	}

	// Removing the Title removes its issues and their comments (DOM-116).
	if s.pg {
		s.exec("DELETE FROM titles WHERE id = " + titleID)
	} else {
		// The test's own SQLite handle does not enable foreign keys per connection.
		conn, err := s.db.Conn(s.Context())
		s.must(err)
		_, err = conn.ExecContext(s.Context(), "PRAGMA foreign_keys = ON")
		s.must(err)
		_, err = conn.ExecContext(s.Context(), "DELETE FROM titles WHERE id = "+titleID)
		s.must(err)
		s.must(conn.Close())
	}
	if s.count("SELECT COUNT(*) FROM issues") != 1 || s.count("SELECT COUNT(*) FROM issue_comments") != 0 {
		t.Fatal("the Title's issues survived its removal")
	}
}
