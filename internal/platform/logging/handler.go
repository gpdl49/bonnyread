// Package logging configures Bonnyread's process logs and removes credentials
// before a record reaches its output handler.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func New(w io.Writer, terminal bool, node string, options *slog.HandlerOptions) *slog.Logger {
	var output slog.Handler = slog.NewJSONHandler(w, options)
	if terminal {
		output = slog.NewTextHandler(w, options)
	}
	return slog.New(&handler{output: output, node: node})
}

type handler struct {
	output slog.Handler
	node   string
	scopes []scope
}

const maxValueDepth = 12

type scope struct {
	group string
	attrs []slog.Attr
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.output.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	clean := slog.NewRecord(record.Time, record.Level, Scrub(record.Message), record.PC)
	metadata := slog.NewRecord(record.Time, record.Level, "", 0)
	metadata.AddAttrs(slog.String("node", h.node))
	contextAttrs(ctx, &metadata)
	var fixed [8]slog.Attr
	root := fixed[:0]
	metadata.Attrs(func(attr slog.Attr) bool {
		root = append(root, scrubAttr(attr, 0))
		return true
	})

	output := h.output
	if len(h.scopes) == 0 {
		clean.AddAttrs(root...)
	} else {
		output = output.WithAttrs(root)
	}

	grouped := false
	for _, scope := range h.scopes {
		if scope.group != "" {
			key := Scrub(scope.group)
			if sensitiveKey(scope.group) {
				clean.AddAttrs(slog.String(key, metrics.Marker))
				return output.Handle(ctx, clean)
			}
			output = output.WithGroup(key)
			grouped = true
		} else {
			attrs := make([]slog.Attr, 0, len(scope.attrs))
			for _, attr := range scope.attrs {
				if grouped || !hasKey(root, attr.Key) {
					attrs = append(attrs, scrubAttr(attr, 0))
				}
			}
			output = output.WithAttrs(attrs)
		}
	}
	record.Attrs(func(attr slog.Attr) bool {
		if grouped || !hasKey(root, attr.Key) {
			// River logs the formatted panic a second time as an error.
			if attr.Key == "error" && strings.HasSuffix(record.Message, ": Job panicked") {
				attr.Value = slog.StringValue(metrics.Marker)
			}
			clean.AddAttrs(scrubAttr(attr, 0))
		}
		return true
	})
	return output.Handle(ctx, clean)
}

func hasKey(attrs []slog.Attr, key string) bool {
	for _, attr := range attrs {
		if attr.Key == key {
			return true
		}
	}
	return false
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.withScope(scope{attrs: bindAttrs(attrs)})
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.withScope(scope{group: name})
}

func (h *handler) withScope(next scope) slog.Handler {
	nextHandler := *h
	nextHandler.scopes = make([]scope, len(h.scopes)+1)
	copy(nextHandler.scopes, h.scopes)
	nextHandler.scopes[len(h.scopes)] = next
	return &nextHandler
}

// Resolve bound values once, as slog's built-in handlers do. Keep the
// redaction decision until Handle so new secrets cover old loggers.
func bindAttrs(attrs []slog.Attr) []slog.Attr {
	bound := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		bound[i] = slog.Attr{Key: attr.Key, Value: normalize(attr.Value)}
	}
	return bound
}

func scrubAttr(attr slog.Attr, depth int) slog.Attr {
	key := Scrub(attr.Key)
	if depth >= maxValueDepth || sensitiveKey(attr.Key) {
		return slog.String(key, metrics.Marker)
	}
	value := normalize(attr.Value)
	switch value.Kind() {
	case slog.KindString:
		value = slog.StringValue(Scrub(value.String()))
	case slog.KindGroup:
		group := value.Group()
		clean := make([]slog.Attr, len(group))
		for i, child := range group {
			clean[i] = scrubAttr(child, depth+1)
		}
		value = slog.GroupValue(clean...)
	}
	return slog.Attr{Key: key, Value: value}
}

func normalize(value slog.Value) slog.Value {
	value = value.Resolve()
	if value.Kind() == slog.KindAny {
		return slogValue(reflect.ValueOf(value.Any()), 0)
	}
	return value
}

// slogValue turns compound values into safe slog values without calling a
// custom JSON marshaler or letting the output handler print the original value.
func slogValue(value reflect.Value, depth int) slog.Value {
	if !value.IsValid() {
		return slog.AnyValue(nil)
	}
	if depth >= maxValueDepth {
		return slog.StringValue(metrics.Marker)
	}
	switch v := value.Interface().(type) {
	case time.Time:
		return slog.TimeValue(v)
	case error:
		return slog.StringValue(fmt.Sprint(v))
	case slog.LogValuer:
		result := slog.AnyValue(v).Resolve()
		if result.Kind() == slog.KindAny {
			return slogValue(reflect.ValueOf(result.Any()), depth+1)
		}
		return result
	case fmt.Stringer:
		return slog.StringValue(fmt.Sprint(v))
	case []byte:
		return slog.StringValue(string(v))
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		return slogValue(value.Elem(), depth+1)
	case reflect.String:
		return slog.StringValue(value.String())
	case reflect.Bool:
		return slog.BoolValue(value.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return slog.Int64Value(value.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return slog.Uint64Value(value.Uint())
	case reflect.Float32, reflect.Float64:
		return slog.Float64Value(value.Float())
	case reflect.Struct:
		return structValue(value, depth)
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			break
		}
		attrs := make([]slog.Attr, 0, value.Len())
		iter := value.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			attrs = append(attrs, member(key, iter.Value(), depth))
		}
		return slog.GroupValue(attrs...)
	case reflect.Array, reflect.Slice:
		attrs := make([]slog.Attr, value.Len())
		for i := range attrs {
			attrs[i] = member(fmt.Sprint(i), value.Index(i), depth)
		}
		return slog.GroupValue(attrs...)
	}
	return slog.StringValue(metrics.Marker)
}

func structValue(value reflect.Value, depth int) slog.Value {
	attrs := make([]slog.Attr, 0, value.NumField())
	for i := range value.NumField() {
		field := value.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if _, secret := field.Tag.Lookup("secret"); secret {
			attrs = append(attrs, slog.String(name, metrics.Marker))
			continue
		}
		attrs = append(attrs, member(name, value.Field(i), depth))
	}
	return slog.GroupValue(attrs...)
}

func member(key string, value reflect.Value, depth int) slog.Attr {
	if sensitiveKey(key) {
		return slog.String(key, metrics.Marker)
	}
	return slog.Attr{Key: key, Value: slogValue(value, depth+1)}
}
