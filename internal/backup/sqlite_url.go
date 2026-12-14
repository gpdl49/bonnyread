package backup

import (
	"net/url"
)

type urlPath struct {
	path string
}

func (p urlPath) sqliteURL() string {
	query := url.Values{
		"_pragma": {"foreign_keys(1)"},
	}
	return (&url.URL{Scheme: "file", Path: p.path, RawQuery: query.Encode()}).String()
}
