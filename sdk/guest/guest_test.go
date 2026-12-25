package guest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// These tests drive the exported ABI functions the way the host does:
// bonny_alloc, write the request, call the operation, copy the result, then
// bonny_free.

func reset(t *testing.T) {
	t.Helper()
	registered, pinned, result = nil, map[uint32][]byte{}, nil
	t.Cleanup(func() { registered, pinned, result = nil, map[uint32][]byte{}, nil })
}

// request copies data into a fresh bonny_alloc buffer, as the host does.
func request(t *testing.T, data string) (uint32, uint32) {
	t.Helper()
	ptr := alloc(uint32(len(data)))
	if ptr == 0 {
		t.Fatal("bonny_alloc returned a null pointer")
	}
	copy(pinned[ptr], data)
	return ptr, uint32(len(data))
}

// read unpacks a result and checks it points at the guest's live result.
func read(t *testing.T, packed uint64) (string, bool) {
	t.Helper()
	ptr, length := uint32(packed>>32), uint32(packed)
	failed := length&errorFlag != 0
	length &^= errorFlag
	if ptr != addressOf(result) || int(length) != len(result) {
		t.Fatalf("result %#x/%d does not describe the live result", ptr, length)
	}
	return string(result), failed
}

// call runs one host-style operation and checks the host's free succeeds.
func call(t *testing.T, data string, op func(ptr, length uint32) uint64) (string, bool) {
	t.Helper()
	ptr, length := request(t, data)
	out, failed := read(t, op(ptr, length))
	free(ptr, length)
	return out, failed
}

func expectPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s did not panic", name)
		}
	}()
	fn()
}

type searchIn struct {
	Term string `json:"term"`
}

type searchOut struct {
	Term  string `json:"term"`
	Calls int    `json:"calls"`
}

func TestABIVersion(t *testing.T) {
	if ABIVersion != 1 {
		t.Fatalf("ABIVersion = %d", ABIVersion)
	}
}

func TestDescribeAndConfigure(t *testing.T) {
	reset(t)
	out, failed := read(t, describe())
	if !failed || !strings.Contains(out, "Register") {
		t.Fatalf("describe before Register = %q, %v", out, failed)
	}
	out, failed = call(t, `{}`, configure)
	if !failed || !strings.Contains(out, "Register") {
		t.Fatalf("configure before Register = %q, %v", out, failed)
	}

	var config json.RawMessage
	Register(Plugin{
		Describe: func() (any, error) { return map[string]any{"id": "synthetic", "abi": ABIVersion}, nil },
		Configure: func(c json.RawMessage) (any, error) {
			if string(c) == `{"reject":true}` {
				return nil, errors.New("synthetic configuration rejected")
			}
			config = c
			return map[string]bool{"ok": true}, nil
		},
	})
	out, failed = read(t, describe())
	if failed || out != `{"abi":1,"id":"synthetic"}` {
		t.Fatalf("describe = %q, %v", out, failed)
	}
	out, failed = call(t, `{"synthetic":true}`, configure)
	if failed || out != `{"ok":true}` {
		t.Fatalf("configure = %q, %v", out, failed)
	}
	if string(config) != `{"synthetic":true}` {
		t.Fatalf("configure kept %q after the host freed the request", config)
	}
	out, failed = call(t, `{"reject":true}`, configure)
	if !failed || out != "synthetic configuration rejected" {
		t.Fatalf("rejected configure = %q, %v", out, failed)
	}
	if HeldBuffers() != 0 {
		t.Fatalf("held %d buffers after the host freed them", HeldBuffers())
	}
}

func TestRegisterMisuse(t *testing.T) {
	reset(t)
	expectPanic(t, "Register without callbacks", func() { Register(Plugin{}) })
	ok := Plugin{
		Describe:  func() (any, error) { return nil, nil },
		Configure: func(json.RawMessage) (any, error) { return nil, nil },
	}
	Register(ok)
	expectPanic(t, "second Register", func() { Register(ok) })
}

func TestMemoryOwnership(t *testing.T) {
	reset(t)
	a, b := alloc(4), alloc(4)
	if a == 0 || b == 0 || a == b {
		t.Fatalf("bonny_alloc returned %#x and %#x", a, b)
	}
	if zero := alloc(0); zero == 0 {
		t.Fatal("bonny_alloc(0) returned a null pointer")
	} else {
		free(zero, 0)
	}
	if HeldBuffers() != 2 {
		t.Fatalf("HeldBuffers = %d, want 2", HeldBuffers())
	}

	// The handler's input is a copy: overwriting or freeing the host's
	// buffer afterwards does not change what the plug-in kept.
	var kept json.RawMessage
	copy(pinned[a], `"ab"`)
	out, failed := read(t, HandleRaw(a, 4, func(in json.RawMessage) (json.RawMessage, error) {
		kept = in
		return in, nil
	}))
	copy(pinned[a], `"zz"`)
	if failed || out != `"ab"` || string(kept) != `"ab"` {
		t.Fatalf("result %q (failed %v), kept %q", out, failed, kept)
	}
	free(a, 4)
	free(b, 4)

	expectPanic(t, "double free", func() { free(a, 4) })
	c := alloc(8)
	expectPanic(t, "free with the wrong length", func() { free(c, 7) })
	expectPanic(t, "free of an unknown pointer", func() { free(c+1, 8) })
	free(c, 8)
	if HeldBuffers() != 0 {
		t.Fatalf("HeldBuffers = %d, want 0", HeldBuffers())
	}

	out, failed = read(t, HandleRaw(c, 8, func(in json.RawMessage) (json.RawMessage, error) { return in, nil }))
	if !failed || !strings.Contains(out, "bonny_alloc") {
		t.Fatalf("operation on a freed buffer = %q, %v", out, failed)
	}
	ptr, _ := request(t, `{}`)
	out, failed = read(t, HandleRaw(ptr, 3, func(in json.RawMessage) (json.RawMessage, error) { return in, nil }))
	if !failed {
		t.Fatalf("operation with a length past the buffer = %q", out)
	}
}

func TestRepeatedCalls(t *testing.T) {
	reset(t)
	calls := 0
	search := func(in searchIn) (searchOut, error) {
		calls++
		return searchOut{Term: in.Term, Calls: calls}, nil
	}
	op := func(ptr, length uint32) uint64 {
		if HeldBuffers() != 1 {
			t.Fatalf("HeldBuffers during a call = %d, want 1", HeldBuffers())
		}
		return Handle(ptr, length, search)
	}

	ptr, length := request(t, `{"term":"first"}`)
	first := op(ptr, length)
	firstOut, _ := read(t, first)
	free(ptr, length)
	firstData := result

	for n := 2; n <= 1000; n++ {
		out, failed := call(t, `{"term":"again"}`, op)
		want := `{"term":"again","calls":` + itoa(n) + `}`
		if failed || out != want {
			t.Fatalf("call %d = %q, %v", n, out, failed)
		}
	}
	// Each result replaces the previous one, which the host has copied.
	if &result[0] == &firstData[0] {
		t.Fatal("the first result is still the live result")
	}
	if firstOut != `{"term":"first","calls":1}` {
		t.Fatalf("first result = %q", firstOut)
	}
	if HeldBuffers() != 0 {
		t.Fatalf("held %d buffers after 1000 freed calls", HeldBuffers())
	}
}

func TestGuestErrors(t *testing.T) {
	reset(t)
	for _, tc := range []struct {
		name, input, want string
		op                func(ptr, length uint32) uint64
	}{
		{"handler error", `{"term":"x"}`, "synthetic rejection", func(p, l uint32) uint64 {
			return Handle(p, l, func(searchIn) (searchOut, error) { return searchOut{}, errors.New("synthetic rejection") })
		}},
		{"empty error message", `{}`, defaultErrorMessage, func(p, l uint32) uint64 {
			return Handle(p, l, func(searchIn) (searchOut, error) { return searchOut{}, errors.New("") })
		}},
		{"undecodable input", `{"term":1}`, "decode input", func(p, l uint32) uint64 {
			return Handle(p, l, func(searchIn) (searchOut, error) { return searchOut{}, nil })
		}},
		{"unencodable result", `{}`, "encode result", func(p, l uint32) uint64 {
			return Handle(p, l, func(searchIn) (any, error) { return func() {}, nil })
		}},
		{"invalid raw output", `{}`, "invalid JSON", func(p, l uint32) uint64 {
			return HandleRaw(p, l, func(json.RawMessage) (json.RawMessage, error) { return json.RawMessage("not json"), nil })
		}},
		{"empty raw output", `{}`, "invalid JSON", func(p, l uint32) uint64 {
			return HandleRaw(p, l, func(json.RawMessage) (json.RawMessage, error) { return nil, nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, failed := call(t, tc.input, tc.op)
			if !failed || !strings.Contains(out, tc.want) {
				t.Fatalf("got %q (failed %v), want an error containing %q", out, failed, tc.want)
			}
		})
	}

	// An error leaves the instance usable.
	out, failed := call(t, `{"term":"after"}`, func(p, l uint32) uint64 {
		return Handle(p, l, func(in searchIn) (searchOut, error) { return searchOut{Term: in.Term}, nil })
	})
	if failed || out != `{"term":"after","calls":0}` {
		t.Fatalf("call after errors = %q, %v", out, failed)
	}

	// A panic is not converted: it propagates and traps the instance.
	ptr, length := request(t, `{}`)
	expectPanic(t, "panicking handler", func() {
		Handle(ptr, length, func(searchIn) (searchOut, error) { panic("synthetic guest failure") })
	})
}

func itoa(n int) string {
	data, _ := json.Marshal(n)
	return string(data)
}
