// Command joinstaged writes the joined staged request document.
package main

import (
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/api/openapi"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: joinstaged <output>")
		os.Exit(2)
	}
	sources := make([][]byte, len(openapi.StagedSources))
	for i, name := range openapi.StagedSources {
		raw, err := os.ReadFile(name)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		sources[i] = raw
	}
	joined, err := openapi.Join(openapi.StagedSources, sources)
	if err == nil {
		err = os.WriteFile(os.Args[1], joined, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
