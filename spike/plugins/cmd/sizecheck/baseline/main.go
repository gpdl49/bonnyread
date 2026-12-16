// Command baseline is the binary-size control for cmd/sizecheck: it reads a
// guest file and prints its length, with no WASM runtime linked.
package main

import (
	"context"
	"fmt"
	"os"
)

func main() {
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = context.Background()
	fmt.Println(len(b))
}
