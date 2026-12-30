// Command migration-lint verifies new or modified Atlas SQL files.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func main() {
	prerelease := flag.Bool("pre-release", false, "permit D25 pre-release exceptions (table rebuilds, column and table drops on the tables a header names)")
	flag.Parse()

	failed := false
	for _, path := range flag.Args() {
		data, err := os.ReadFile(path)
		if err == nil {
			err = store.LintCatalogMigration(path, data, *prerelease)
		}
		if err == nil {
			// Accepted D25 exceptions are reported, never silent.
			if tables, reason, ok := store.PrereleaseException(data); ok {
				fmt.Printf("%s: D25 pre-release exception for %s: %s\n", path, tables, reason)
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}
