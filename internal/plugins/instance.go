package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

const (
	errorFlag = 1 << 31
	stderrCap = 4096
)

var (
	requestParams = []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}
	resultTypes   = []api.ValueType{api.ValueTypeI64}

	ErrClosed       = errors.New("plug-in instance is closed")
	ErrInputTooLong = errors.New("plug-in input exceeds the linear memory limit")
	ErrNoOperation  = errors.New("plug-in operation is unavailable")
)

// GuestError is an application error returned by a healthy guest.
type GuestError struct{ Message string }

func (e *GuestError) Error() string { return "plug-in: " + e.Message }

// ExecutionError reports a failed execution. The instance has been discarded.
// Stderr contains up to the first 4 KiB written during the invocation.
type ExecutionError struct {
	Export string
	Cause  error
	Stderr string
}

func (e *ExecutionError) Error() string { return fmt.Sprintf("plug-in %s: %v", e.Export, e.Cause) }
func (e *ExecutionError) Unwrap() error { return e.Cause }

// Instance is one initialized reactor. Its caller must serialize operations
// on the instance, including Close.
type Instance struct {
	module     api.Module
	env        *hostEnv
	stderr     *guestStderr
	timeout    time.Duration
	inputLimit int
}

func (i *Instance) Close(ctx context.Context) error {
	i.env.forget(i.module)
	return i.module.Close(ctx)
}

func (i *Instance) Describe(ctx context.Context) (json.RawMessage, error) {
	return i.invoke(ctx, "bonny_describe", nil, false)
}

func (i *Instance) Configure(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	return i.invoke(ctx, "bonny_configure", input, true)
}

// Call invokes a kind-specific export or the optional bonny_test. The caller
// supplies the complete export name and owns the operation's JSON schema.
func (i *Instance) Call(ctx context.Context, export string, input json.RawMessage) (json.RawMessage, error) {
	switch export {
	case "bonny_abi", "bonny_alloc", "bonny_free", "bonny_describe", "bonny_configure":
		return nil, fmt.Errorf("%w: %q", ErrNoOperation, export)
	}
	if !strings.HasPrefix(export, "bonny_") || export == "bonny_" {
		return nil, fmt.Errorf("%w: %q", ErrNoOperation, export)
	}
	return i.invoke(ctx, export, input, true)
}

// invoke records the call's span (PLT-104) and metrics (PLT-096) around
// call.
func (i *Instance) invoke(ctx context.Context, export string, input json.RawMessage, hasInput bool) (output json.RawMessage, err error) {
	plugin := i.env.Manifest.ID
	started := time.Now()
	err = telemetry.PluginCall(ctx, export, func(ctx context.Context) error {
		output, err = i.call(ctx, export, input, hasInput)
		if telemetry.Enabled() {
			trace.SpanFromContext(ctx).SetAttributes(attribute.String("plugin.id", plugin),
				attribute.String("plugin.outcome", pluginOutcome(err)))
		}
		return err
	})
	series.PluginCall(plugin, export, pluginOutcome(err), time.Since(started))
	return output, err
}

func pluginOutcome(err error) string {
	var guest *GuestError
	var execution *ExecutionError
	switch {
	case err == nil:
		return series.PluginOK
	case errors.As(err, &guest):
		return series.PluginGuestError
	case errors.As(err, &execution) && errors.Is(execution.Cause, context.DeadlineExceeded):
		return series.PluginTimeout
	case errors.As(err, &execution):
		return series.PluginTrap
	default:
		return series.PluginError
	}
}

func (i *Instance) call(ctx context.Context, export string, input json.RawMessage, hasInput bool) (json.RawMessage, error) {
	if i.module.IsClosed() {
		return nil, ErrClosed
	}
	ctx, cancel := context.WithTimeout(guestContext{ctx}, i.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fn := i.module.ExportedFunction(export)
	var params []api.ValueType
	if hasInput {
		params = requestParams
	}
	if fn == nil || !signatureMatches(fn.Definition(), params, resultTypes) {
		return nil, fmt.Errorf("%w: %q", ErrNoOperation, export)
	}
	if len(input) > i.inputLimit {
		return nil, ErrInputTooLong
	}
	if hasInput && !json.Valid(input) {
		return nil, errors.New("plug-in input must be valid JSON")
	}

	i.stderr.Reset()
	var args []uint64
	if hasInput {
		size := uint64(len(input))
		result, err := i.module.ExportedFunction("bonny_alloc").Call(ctx, size)
		if err != nil {
			return nil, i.discard(ctx, "bonny_alloc", err)
		}
		ptr := uint32(result[0])
		if ptr == 0 || !i.module.Memory().Write(ptr, input) {
			return nil, i.discard(ctx, "bonny_alloc", errors.New("invalid input pointer"))
		}
		args = []uint64{uint64(ptr), size}
	}
	result, err := fn.Call(ctx, args...)
	if err != nil {
		return nil, i.discard(ctx, export, err)
	}
	output, failed, err := i.readResult(result[0])
	if err != nil {
		return nil, i.discard(ctx, export, err)
	}
	if hasInput {
		// The host owns the request allocation. The guest owns the response,
		// so copy it before calling back into the guest for cleanup.
		if _, err := i.module.ExportedFunction("bonny_free").Call(ctx, args...); err != nil {
			return nil, i.discard(ctx, "bonny_free", err)
		}
	}
	if failed {
		return nil, &GuestError{Message: string(output)}
	}
	return output, nil
}

func (i *Instance) readResult(packed uint64) (json.RawMessage, bool, error) {
	ptr, length := uint32(packed>>32), uint32(packed)
	failed := length&errorFlag != 0
	view, ok := i.module.Memory().Read(ptr, length&^errorFlag)
	if !ok {
		return nil, false, errors.New("result is outside linear memory")
	}
	if !failed && !json.Valid(view) {
		return nil, false, errors.New("result must be valid JSON")
	}
	return bytes.Clone(view), failed, nil
}

func (i *Instance) discard(ctx context.Context, export string, err error) error {
	_ = i.Close(context.Background())
	return executionError(ctx, export, err, i.stderr)
}

func executionError(ctx context.Context, export string, err error, stderr *guestStderr) error {
	var exit *sys.ExitError
	if errors.As(err, &exit) && ctx.Err() != nil {
		switch exit.ExitCode() {
		case sys.ExitCodeContextCanceled, sys.ExitCodeDeadlineExceeded:
			err = ctx.Err()
		}
	}
	return &ExecutionError{Export: export, Cause: err, Stderr: stderr.String()}
}

type guestStderr struct{ buffer bytes.Buffer }

func (s *guestStderr) Reset()         { s.buffer.Reset() }
func (s *guestStderr) String() string { return s.buffer.String() }

func (s *guestStderr) Write(p []byte) (int, error) {
	keep := min(len(p), stderrCap-s.buffer.Len())
	_, _ = s.buffer.Write(p[:keep])
	return len(p), nil
}
