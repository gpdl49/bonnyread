package httpapi

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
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
