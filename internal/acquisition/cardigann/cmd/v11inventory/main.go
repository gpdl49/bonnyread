// Command v11inventory inventories template-shaped YAML scalars in a pinned,
// flat definitions directory. See README.md for the provenance contract.
package main

import (
	"os"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/v11"
)

func main() { os.Exit(v11.Main(os.Args[1:], os.Stdout, os.Stderr)) }
