package releaseparser

import "errors"

var (
	ErrNotParsed         = errors.New("release title has no recognisable TV numbering")
	ErrInvalidMovieTitle = errors.New("release title exceeds the size limit or is invalid UTF-8")
	ErrInvalidTVTitle    = errors.New("release title exceeds the size limit or is invalid UTF-8")
	ErrMovieMatchTimeout = errors.New("movie release pattern match timed out")
	ErrTVMatchTimeout    = errors.New("tv release pattern match timed out")
)
