// Command cardigannrecord records public search responses of a pinned
// Cardigann definition as offline fixtures for the golden suite. See
// ../v11inventory/README.md#golden-suite-in-ci.
package main

import "github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"

func main() { engine.RecordMain() }
