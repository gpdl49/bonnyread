// Command probe reports which project keys a build carries, for the
// projectkeys linker test. It prints presence only, never a key.
package main

import (
	"fmt"

	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
)

func main() {
	for _, source := range projectkeys.Sources {
		fmt.Printf("%s=%t\n", source, projectkeys.Has(source))
	}
}
