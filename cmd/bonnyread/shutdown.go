package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	defaultShutdownGrace = 25 * time.Second
	// The chart reserves 3s, leaving Kubernetes time to observe the exit.
	shutdownClosingBudget = 2750 * time.Millisecond
)

func terminationContext() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-signals:
			cancel()
		case <-done:
			return
		}
		select {
		case sig := <-signals:
			os.Exit(128 + int(sig.(syscall.Signal)))
		case <-done:
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		close(done)
		cancel()
	}
}

func shutdownDuration(key string, fallback time.Duration) (time.Duration, error) {
	value := bootstrapValue(key)
	if value == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < 0 {
		return 0, fmt.Errorf("BONNYREAD_%s must be a non-negative duration", key)
	}
	return duration, nil
}

// closeListeners first ends SSE, then gives all listeners the same window
// for in-flight requests. The caller retains time for the database cleanup.
// Listeners with their own shutdown timeout cannot extend this window.
func closeListeners(ctx context.Context, endStreams func(), listeners ...func(context.Context) error) error {
	endStreams()
	ctx, cancel := context.WithTimeout(ctx, 1250*time.Millisecond)
	defer cancel()
	results := make(chan error, len(listeners))
	for _, closeListener := range listeners {
		go func() { results <- closeListener(ctx) }()
	}
	var err error
	for range listeners {
		select {
		case result := <-results:
			err = errors.Join(err, result)
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}

var errStreamsClosing = errors.New("server is shutting down")

// shutdownStreams links SSE requests to the stream shutdown phase while
// leaving other requests to the HTTP listeners' normal shutdown handling.
func shutdownStreams(next http.Handler) (http.Handler, func()) {
	streams, end := context.WithCancel(context.Background())
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/events" || r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		stop := context.AfterFunc(streams, func() { cancel(errStreamsClosing) })
		defer stop()
		if streams.Err() != nil {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		response := &shutdownResponse{ResponseWriter: w}
		next.ServeHTTP(response, r.WithContext(ctx))
		if errors.Is(context.Cause(ctx), errStreamsClosing) && response.streaming && r.Context().Err() == nil {
			controller := http.NewResponseController(w)
			_ = controller.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
			_, _ = fmt.Fprint(w, "retry: 3000\n\n")
			_ = controller.Flush()
		}
	})
	return handler, end
}

type shutdownResponse struct {
	http.ResponseWriter
	streaming bool
}

func (w *shutdownResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *shutdownResponse) WriteHeader(status int) {
	w.streaming = w.Header().Get("Content-Type") == "text/event-stream"
	w.ResponseWriter.WriteHeader(status)
}

func (w *shutdownResponse) Write(body []byte) (int, error) {
	w.streaming = w.Header().Get("Content-Type") == "text/event-stream"
	return w.ResponseWriter.Write(body)
}
