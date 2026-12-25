//go:build wasip1

// Command synthetic is a minimal plug-in built on the guest SDK. It uses
// synthetic data only and requests no capabilities. Build it as a reactor:
//
//	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o synthetic.wasm ./examples/synthetic
package main

import (
	"encoding/json"
	"errors"

	"github.com/gpdl49/bonnyread/sdk/guest"
)

type manifest struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	ABI     int    `json:"abi"`
	Kind    string `json:"kind"`
}

type searchRequest struct {
	Term string `json:"term"`
}

type searchResponse struct {
	Term       string `json:"term"`
	Calls      int    `json:"calls"`
	Configured bool   `json:"configured"`
	// Held is guest.HeldBuffers during the call: 1 while the host owns only
	// the current input.
	Held int `json:"held"`
}

var (
	settings json.RawMessage
	calls    int
)

func init() {
	guest.Register(guest.Plugin{
		Describe: func() (any, error) {
			return manifest{ID: "example.synthetic", Version: "0.0.0", ABI: guest.ABIVersion, Kind: "subtitle_provider"}, nil
		},
		Configure: func(config json.RawMessage) (any, error) {
			settings = config
			return map[string]bool{"ok": true}, nil
		},
	})
}

func main() {}

//go:wasmexport bonny_search
func search(ptr, length uint32) uint64 {
	return guest.Handle(ptr, length, func(req searchRequest) (searchResponse, error) {
		if req.Term == "" {
			return searchResponse{}, errors.New("term is required")
		}
		calls++
		return searchResponse{Term: req.Term, Calls: calls, Configured: settings != nil, Held: guest.HeldBuffers()}, nil
	})
}

//go:wasmexport bonny_test
func test(ptr, length uint32) uint64 {
	return guest.HandleRaw(ptr, length, func(json.RawMessage) (json.RawMessage, error) {
		if settings == nil {
			return nil, errors.New("not configured")
		}
		return settings, nil
	})
}

//go:wasmexport bonny_panic
func panicking(ptr, length uint32) uint64 {
	return guest.Handle(ptr, length, func(struct{}) (struct{}, error) {
		panic("synthetic guest failure")
	})
}
