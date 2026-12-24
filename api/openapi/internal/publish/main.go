// Command publish writes the published contract: the bundled first-live
// document with the joined request document merged in (openapi.Publish).
package main

import (
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/api/openapi"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: publish <bundled first-live.yaml> <p1-staged.yaml> <output>")
		os.Exit(2)
	}
	live, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	requests, err := os.ReadFile(os.Args[2])
	if err != nil {
		fail(err)
	}
	published, err := openapi.Publish(live, requests)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(os.Args[3], published, 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
