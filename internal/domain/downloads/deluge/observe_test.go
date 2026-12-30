package deluge

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	lookupParams = `[{"id":["` + hash + `"]},["name","state","download_location","progress","is_finished","private","piece_length"]]`
	pausedRow    = `{"name":"x","state":"Paused","download_location":"/fixture/movie","progress":25,"is_finished":false,"private":true,"piece_length":16384}`
)

func observeStep(row string) step {
	return step{method: "core.get_torrents_status", params: lookupParams, result: fmt.Sprintf(`{%q:%s}`, hash, row)}
}

func TestExactObservation(t *testing.T) {
	for _, tc := range []struct {
		name, row                 string
		wantProgress              float64
		wantPrivacy, wantFinished string
	}{
		{"paused", pausedRow, .25, "true", "false"},
		{"metadata pending", `{"private":false,"piece_length":0}`, -1, "unknown", "unknown"},
		{"metadata evidence missing", `{"private":false}`, -1, "unknown", "unknown"},
		{"omitted privacy", `{"piece_length":16384,"is_finished":true}`, -1, "unknown", "true"},
		{"public zero progress", `{"private":false,"piece_length":16384,"progress":0}`, 0, "false", "unknown"},
		{"error task complete", `{"state":"Error","progress":100,"is_finished":false}`, 1, "unknown", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := session(t, observeStep(tc.row)).Lookup(t.Context(), strings.ToUpper(hash))
			if err != nil || got.Hash != hash {
				t.Fatalf("lookup: %+v %v", got, err)
			}
			if tc.name == "paused" && (got.Name != "x" || got.State != "Paused" || got.SavePath != "/fixture/movie") {
				t.Fatal("wrong status metadata")
			}
			if !matchesBool(got.Private, tc.wantPrivacy) || !matchesBool(got.Finished, tc.wantFinished) {
				t.Fatal("wrong privacy or completion")
			}
			if got.Progress == nil && tc.wantProgress != -1 || got.Progress != nil && *got.Progress != tc.wantProgress {
				t.Fatal("wrong task progress")
			}
		})
	}
}

func matchesBool(value *bool, want string) bool {
	if value == nil {
		return want == "unknown"
	}
	return fmt.Sprint(*value) == want
}

func TestResumeGuard(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		want         error
	}{
		{"absent", "{}", ErrNotFound},
		{"different id", `{"other":{}}`, ErrResponse},
		{"extra id", `{"other":{},"` + hash + `":` + pausedRow + `}`, ErrResponse},
		{"null row", observeStep("null").result, ErrResponse},
		{"unreported completion", observeStep(strings.Replace(pausedRow, `"is_finished":false,`, "", 1)).result, ErrResumePrecondition},
		{"finished", observeStep(strings.Replace(pausedRow, `"is_finished":false`, `"is_finished":true`, 1)).result, ErrResumePrecondition},
		{"moved", observeStep(strings.Replace(pausedRow, "/fixture/movie", "/elsewhere", 1)).result, ErrResumePrecondition},
		{"running", observeStep(strings.Replace(pausedRow, "Paused", "Downloading", 1)).result, ErrResumePrecondition},
		{"bad progress", observeStep(strings.Replace(pausedRow, "25", "125", 1)).result, ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := observeStep(pausedRow)
			step.result = tc.result
			s := session(t, step)
			if err := s.ResumePaused(t.Context(), hash, "/fixture/movie"); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	s := session(t)
	for _, args := range [][2]string{{"", "/fixture/movie"}, {"*", "/fixture/movie"}, {hash, ""}, {hash, "/fixture/../movie"}} {
		if err := s.ResumePaused(t.Context(), args[0], args[1]); err != ErrConfig {
			t.Fatal("accepted invalid selection")
		}
	}
}

func TestResumeAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result string
		drop   bool
		want   error
	}{
		{"acknowledged", "null", false, nil},
		{"wrong result", "true", false, ErrResponse},
		{"reply lost", "", true, ErrResumeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resume := step{method: "core.resume_torrent", params: `["` + hash + `"]`, result: tc.result, dropReply: tc.drop}
			s := session(t, observeStep(pausedRow), resume)
			err := s.ResumePaused(t.Context(), strings.ToUpper(hash), "/fixture/movie")
			if !errors.Is(err, tc.want) || (err != nil && !errors.Is(err, ErrResumeUnknown)) {
				t.Fatalf("resume: %v", err)
			}
		})
	}
}

func TestDelugeClassification(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        int
		result, fault string
		want          error
	}{
		{"unavailable", 503, "", "", ErrRPC},
		{"unauthorised", 403, "", "", ErrAuth},
		{"expired session", 0, "null", `{"code":1}`, ErrAuth},
		{"unsupported method", 0, "null", `{"code":2}`, ErrMethod},
		{"not found", 0, "{}", "", ErrNotFound},
		{"unknown RPC fault", 0, "null", `{"code":3,"message":"password required to unpack"}`, ErrRPC},
		{"unrecognised observation", 0, "null", "", ErrResponse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reply := step{method: "core.get_torrents_status", params: lookupParams, status: tt.status, result: tt.result, fault: tt.fault}
			if _, err := session(t, reply).Lookup(t.Context(), hash); !errors.Is(err, tt.want) {
				t.Fatalf("lookup = %v, want %v", err, tt.want)
			}
		})
	}
}
