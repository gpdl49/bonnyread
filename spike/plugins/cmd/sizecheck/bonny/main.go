// Command bonny is the binary-size probe for the custom-ABI option: it loads
// a guest and makes one call.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/spike/plugins/bonnyhost"
)

func main() {
	ctx := context.Background()
	b, err := os.ReadFile(os.Args[1])
	check(err)
	p, err := bonnyhost.Load(ctx, b, bonnyhost.Config{CloseOnContextDone: true, MemoryLimitPages: 256})
	check(err)
	inst, err := p.NewInstance(ctx)
	check(err)
	out, err := inst.Call(ctx, bonnyhost.FnScore, []byte(`{"title":"a","candidates":["b"]}`))
	check(err)
	fmt.Println(string(out))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
