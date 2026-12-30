package releaseparser

import (
	"errors"
	"fmt"
)

var (
	ErrAmbiguousTVDate   = fmt.Errorf("%w: air date could be either month-first or day-first", ErrNotParsed)
	ErrNotParsed         = errors.New("release title has no recognisable TV numbering")
	ErrInvalidMovieTitle = errors.New("release title exceeds the size limit or is invalid UTF-8")
	ErrInvalidTVTitle    = errors.New("release title exceeds the size limit or is invalid UTF-8")
	ErrMovieMatchTimeout = errors.New("movie release pattern match timed out")
	ErrTVMatchTimeout    = errors.New("tv release pattern match timed out")
)
