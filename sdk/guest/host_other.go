//go:build !wasip1

package guest

// Native builds have no host. Tests install HostStub to answer host calls;
// it returns the response bytes and whether they are an error message.
var HostStub func(name string, request []byte) (response []byte, failed bool)

// pendingStub holds a response that did not fit the caller's buffer, as the
// host keeps it until result_take.
var pendingStub []byte

func rawCall(name string, req, out []byte) uint64 {
	if HostStub == nil {
		panic("guest: host function " + name + " called without a host")
	}
	response, failed := HostStub(name, req)
	pendingStub = nil
	if len(response) <= len(out) {
		copy(out, response)
	} else {
		pendingStub = response
	}
	packed := uint64(len(response))
	if failed {
		packed |= errorFlag
	}
	return packed
}

func rawTake(buf []byte) bool {
	if pendingStub == nil || len(pendingStub) != len(buf) {
		return false
	}
	copy(buf, pendingStub)
	pendingStub = nil
	return true
}

// NowStub replaces now_ms in native builds.
var NowStub = func() int64 { return 0 }

func rawNow() int64 { return NowStub() }
