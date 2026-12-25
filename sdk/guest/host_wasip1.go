//go:build wasip1

package guest

import "unsafe"

// The imports of module bonny (PLT-147). A plug-in that calls any host
// function imports all of them; the host provides every one and checks the
// grant on each call, not at link time.
//
//go:wasmimport bonny http_do
func hostHttpDo(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny captcha_solve
func hostCaptchaSolve(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny kv_get
func hostKvGet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny kv_put
func hostKvPut(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny kv_delete
func hostKvDelete(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny cache_get
func hostCacheGet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny cache_set
func hostCacheSet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny settings_get
func hostSettingsGet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny session_get
func hostSessionGet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny session_set
func hostSessionSet(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny log
func hostLog(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny regex_match
func hostRegexMatch(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny regex_replace
func hostRegexReplace(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny html_select
func hostHtmlSelect(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny parse_release
func hostParseRelease(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny archive_list
func hostArchiveList(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny archive_read
func hostArchiveRead(reqPtr, reqLen, outPtr, outCap uint32) uint64

//go:wasmimport bonny result_take
func hostResultTake(ptr, length uint32) uint32

//go:wasmimport bonny now_ms
func hostNowMS() int64

// rawCall dispatches a buffered host function by name.
func rawCall(name string, req, out []byte) uint64 {
	reqPtr, outPtr := bufferAddress(req), bufferAddress(out)
	reqLen, outCap := uint32(len(req)), uint32(len(out))
	switch name {
	case "http_do":
		return hostHttpDo(reqPtr, reqLen, outPtr, outCap)
	case "captcha_solve":
		return hostCaptchaSolve(reqPtr, reqLen, outPtr, outCap)
	case "kv_get":
		return hostKvGet(reqPtr, reqLen, outPtr, outCap)
	case "kv_put":
		return hostKvPut(reqPtr, reqLen, outPtr, outCap)
	case "kv_delete":
		return hostKvDelete(reqPtr, reqLen, outPtr, outCap)
	case "cache_get":
		return hostCacheGet(reqPtr, reqLen, outPtr, outCap)
	case "cache_set":
		return hostCacheSet(reqPtr, reqLen, outPtr, outCap)
	case "settings_get":
		return hostSettingsGet(reqPtr, reqLen, outPtr, outCap)
	case "session_get":
		return hostSessionGet(reqPtr, reqLen, outPtr, outCap)
	case "session_set":
		return hostSessionSet(reqPtr, reqLen, outPtr, outCap)
	case "log":
		return hostLog(reqPtr, reqLen, outPtr, outCap)
	case "regex_match":
		return hostRegexMatch(reqPtr, reqLen, outPtr, outCap)
	case "regex_replace":
		return hostRegexReplace(reqPtr, reqLen, outPtr, outCap)
	case "html_select":
		return hostHtmlSelect(reqPtr, reqLen, outPtr, outCap)
	case "parse_release":
		return hostParseRelease(reqPtr, reqLen, outPtr, outCap)
	case "archive_list":
		return hostArchiveList(reqPtr, reqLen, outPtr, outCap)
	case "archive_read":
		return hostArchiveRead(reqPtr, reqLen, outPtr, outCap)
	}
	panic("guest: unknown host function " + name)
}

func rawTake(buf []byte) bool { return hostResultTake(bufferAddress(buf), uint32(len(buf))) == 1 }

func rawNow() int64 { return hostNowMS() }

func bufferAddress(buf []byte) uint32 {
	if len(buf) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(buf))))
}
