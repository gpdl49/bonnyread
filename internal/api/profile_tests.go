package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// TestProfileRegex runs the regex test (07-profiles.md PRF-091) through the
// production normalise-and-compile path and the shared compile cache. It
// needs no backend: it reads and writes no state.
func (s *server) TestProfileRegex(_ context.Context, req gen.TestProfileRegexRequestObject) (gen.TestProfileRegexResponseObject, error) {
	body := gen.ProfileRegexTest{Results: []gen.ProfileRegexSampleResult{}}
	re, err := dotnetregex.Compile(req.Body.Pattern)
	if err != nil {
		var compile *dotnetregex.CompileError
		message := "the pattern does not compile"
		switch {
		case errors.Is(err, dotnetregex.ErrUnknownBlock):
			message = dotnetregex.ErrUnknownBlock.Error()
		case errors.As(err, &compile):
			message = compile.Err.Error()
		}
		body.CompileError = &message
		return gen.TestProfileRegex200JSONResponse(body), nil
	}
	normalized := re.Normalized()
	body.NormalizedPattern = &normalized
	for _, sample := range req.Body.Samples {
		result := gen.ProfileRegexSampleResult{Sample: sample, Groups: []gen.ProfileRegexGroup{}}
		groups, matched, err := re.MatchGroups(dotnetregex.NewText(sample))
		result.Matched, result.TimedOut = matched, errors.Is(err, dotnetregex.ErrTimeout)
		for _, g := range groups {
			group := gen.ProfileRegexGroup{Name: g.Name, Matched: g.Matched}
			if g.Matched {
				index, length, value := g.Index, g.Length, g.Value
				group.Index, group.Length, group.Value = &index, &length, &value
			}
			result.Groups = append(result.Groups, group)
		}
		body.Results = append(body.Results, result)
	}
	return gen.TestProfileRegex200JSONResponse(body), nil
}

// ProfileTestBackend serves the profile testing endpoints that read the
// profile store (07-profiles.md PRF-090, PRF-092, PRF-093). None writes.
type ProfileTestBackend interface {
	TestProfileCustomFormat(context.Context, gen.ProfileFormatTestRequest) (gen.ProfileFormatTest, error)
	SimulateProfile(context.Context, gen.ProfileSimulationRequest) (gen.ProfileSimulation, error)
	CompareProfiles(context.Context, gen.ProfileComparisonRequest) (gen.ProfileComparison, error)
}

func (s *server) profileTestBackend() (ProfileTestBackend, error) {
	backend, ok := s.backend.(ProfileTestBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not test quality profiles."}
	}
	return backend, nil
}

// TestProfileCustomFormat runs custom-format tests (PRF-090).
func (s *server) TestProfileCustomFormat(ctx context.Context, req gen.TestProfileCustomFormatRequestObject) (gen.TestProfileCustomFormatResponseObject, error) {
	backend, err := s.profileTestBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.TestProfileCustomFormat(ctx, *req.Body)
	return gen.TestProfileCustomFormat200JSONResponse(body), err
}

// SimulateProfile ranks releases under a profile (PRF-092).
func (s *server) SimulateProfile(ctx context.Context, req gen.SimulateProfileRequestObject) (gen.SimulateProfileResponseObject, error) {
	backend, err := s.profileTestBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.SimulateProfile(ctx, *req.Body)
	return gen.SimulateProfile200JSONResponse(body), err
}

// CompareProfiles ranks releases under two profiles (PRF-093).
func (s *server) CompareProfiles(ctx context.Context, req gen.CompareProfilesRequestObject) (gen.CompareProfilesResponseObject, error) {
	backend, err := s.profileTestBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CompareProfiles(ctx, *req.Body)
	return gen.CompareProfiles200JSONResponse(body), err
}
