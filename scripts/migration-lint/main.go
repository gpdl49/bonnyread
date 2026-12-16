// Command migration-lint verifies new or modified Atlas SQL files.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/internal/store"
)

func main() {
	prerelease := flag.Bool("pre-release", false, "permit migrations annotated for D25")
	flag.Parse()

	failed := false
	for _, path := range flag.Args() {
		data, err := os.ReadFile(path)
		if err == nil {
			err = store.LintCatalogMigration(path, data, *prerelease)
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
