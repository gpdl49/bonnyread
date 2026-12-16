// Command hangprobe measures what a guest stuck in an infinite loop does to
// the rest of the host process: it starts the guest's spin export, waits
// 200 ms, then times a runtime.GC() (which needs every goroutine to reach a
// safe point) and counts heartbeats from an unrelated goroutine. It always
// exits the process, because a spinning guest cannot be stopped otherwise.
// If the process freezes, even the in-process watchdog cannot fire: run it
// under timeout(1) and treat exit status 124 as "frozen".
//
//	go run ./cmd/hangprobe -abi bonny -close=false -deadline 3s
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/spike/plugins/bonnyhost"
	"github.com/gpdl49/bonnyread/spike/plugins/extismhost"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

func main() {
	abi := flag.String("abi", "bonny", "bonny or extism")
	closeOnDone := flag.Bool("close", true, "WithCloseOnContextDone")
	deadline := flag.Duration("deadline", 3*time.Second, "per-call context deadline")
	watchdog := flag.Duration("watchdog", 6*time.Second, "give up waiting for GC after this")
	flag.Parse()

	ctx := context.Background()
	wasm, err := fixtures.Guest(*abi)
	check(err)
	var spin func(context.Context) error
	switch *abi {
	case "bonny":
		p, err := bonnyhost.Load(ctx, wasm, bonnyhost.Config{CloseOnContextDone: *closeOnDone})
		check(err)
		inst, err := p.NewInstance(ctx)
		check(err)
		spin = func(c context.Context) error { _, err := inst.Call(c, bonnyhost.FnSpin, []byte(`{}`)); return err }
	case "extism":
		p, err := extismhost.Load(ctx, wasm, extismhost.Config{CloseOnContextDone: *closeOnDone})
		check(err)
		inst, err := p.NewInstance(ctx)
		check(err)
		spin = func(c context.Context) error { _, _, err := inst.CallWithContext(c, "spin", []byte(`{}`)); return err }
	default:
		check(fmt.Errorf("unknown abi %q", *abi))
	}

	var beats atomic.Int64
	go func() {
		for {
			time.Sleep(time.Millisecond)
			beats.Add(1)
		}
	}()

	callCtx, cancel := context.WithTimeout(ctx, *deadline)
	defer cancel()
	start := time.Now()
	callDone := make(chan time.Duration, 1)
	go func() {
		_ = spin(callCtx)
		callDone <- time.Since(start)
	}()
	time.Sleep(200 * time.Millisecond)

	beforeGC := beats.Load()
	prefix := fmt.Sprintf("RESULT hang abi=%s close=%t deadline=%s gomaxprocs=%d", *abi, *closeOnDone, *deadline, runtime.GOMAXPROCS(0))
	fmt.Printf("%s phase=before-gc heartbeats_in_first_200ms=%d\n", prefix, beforeGC)
	gcStart := time.Now()
	gcDone := make(chan time.Duration, 1)
	go func() {
		runtime.GC()
		gcDone <- time.Since(gcStart)
	}()
	select {
	case d := <-gcDone:
		var call string
		select {
		case c := <-callDone:
			call = c.String()
		case <-time.After(*watchdog):
			call = "not-returned"
		}
		fmt.Printf("%s phase=after-gc gc_returned=yes gc_took=%s heartbeats_after_gc_start=%d call_returned_after=%s\n",
			prefix, d.Round(time.Millisecond), beats.Load()-beforeGC, call)
	case <-time.After(*watchdog):
		fmt.Printf("%s phase=after-gc gc_returned=no waited=%s heartbeats_after_gc_start=%d\n",
			prefix, *watchdog, beats.Load()-beforeGC)
	}
	os.Exit(0)
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
