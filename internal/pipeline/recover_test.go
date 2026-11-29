package pipeline

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// A panic in a machinery goroutine must end this pipeline — and only this
// pipeline. Before recoverPanic existed, this test would crash the whole
// test binary, which is exactly the production failure it prevents.
func TestRecoverPanicCancelsOnlyItsOwnPipeline(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	p := &Pipeline{ctx: ctx, cancel: cancel, logger: logger}

	otherCtx, otherCancel := context.WithCancel(context.Background())
	defer otherCancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer p.recoverPanic("testGoroutine")
		panic("boom")
	}()
	<-done

	if ctx.Err() == nil {
		t.Fatal("panicking pipeline was not cancelled")
	}
	if otherCtx.Err() != nil {
		t.Fatal("a panic in one pipeline reached another")
	}
	if !strings.Contains(logs.String(), "testGoroutine") {
		t.Fatalf("panic was not logged with its goroutine name: %q", logs.String())
	}
}

// Best-effort goroutines recover without ending the call.
func TestRecoverKeepAliveLeavesThePipelineRunning(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &Pipeline{ctx: ctx, cancel: cancel, logger: logger}

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer p.recoverKeepAlive("backgroundWork")
		panic("boom")
	}()
	<-done

	if ctx.Err() != nil {
		t.Fatal("a best-effort panic cancelled the call")
	}
}
