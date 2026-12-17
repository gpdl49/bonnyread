// Command extism is the binary-size probe for the Extism option: it loads a
// guest and makes one call.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/spike/plugins/extismhost"
)

func main() {
	ctx := context.Background()
	b, err := os.ReadFile(os.Args[1])
	check(err)
	p, err := extismhost.Load(ctx, b, extismhost.Config{CloseOnContextDone: true, MaxPages: 256})
	check(err)
	inst, err := p.NewInstance(ctx)
	check(err)
	_, out, err := inst.Call("score_subtitles", []byte(`{"title":"a","candidates":["b"]}`))
	check(err)
	fmt.Println(string(out))
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
