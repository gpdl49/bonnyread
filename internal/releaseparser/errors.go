package releaseparser

import (
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

// The sentinels retain their existing identities through the Arr adapter.
var (
	ErrNotParsed         = tv.ErrNotParsed
	ErrInvalidMovieTitle = movie.ErrInvalidTitle
	ErrInvalidTVTitle    = tv.ErrInvalidTitle
	ErrMovieMatchTimeout = movie.ErrMatchTimeout
	ErrTVMatchTimeout    = tv.ErrMatchTimeout
)
