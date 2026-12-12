//go:build !webui

package web

import "net/http"

func Handler(_ string) (http.Handler, error) {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "The browser client is unavailable in this build", http.StatusServiceUnavailable)
	}), nil
}
