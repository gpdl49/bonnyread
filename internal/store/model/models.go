// Package model contains values stored in the first-live catalog.
package model

type Release struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	NZBURL   string   `json:"nzbUrl"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons"`
}
