package ui

import (
	"bufio"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// blockingReader simulates blocking on stdin until explicitly unblocked.
type blockingReader struct {
	done chan struct{}
}

func (b *blockingReader) Read(p []byte) (n int, err error) {
	<-b.done
	return 0, io.EOF
}

func TestUIGoroutineLeak(t *testing.T) {
	br := &blockingReader{done: make(chan struct{})}
	defer close(br.done)

	reader := bufio.NewReader(br)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	ir := newInteractiveReader(rootCtx, reader)
	defer ir.Close()

	initialGoroutines := runtime.NumGoroutine()

	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		_, _ = ir.readLine(ctx)
		cancel()
	}

	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		ir.pressEnterToContinue(ctx)
		cancel()
	}

	time.Sleep(50 * time.Millisecond)
	finalGoroutines := runtime.NumGoroutine()

	if finalGoroutines-initialGoroutines > 3 {
		t.Fatalf("Leaked goroutines! Initial: %d, Final: %d", initialGoroutines, finalGoroutines)
	}
}

func TestUIPostEOF(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("hello\n"))
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	ir := newInteractiveReader(rootCtx, reader)
	defer ir.Close()

	// First read gets "hello"
	line1, ok := ir.readLine(rootCtx)
	if !ok || line1 != "hello" {
		t.Fatalf("expected ('hello', true), got (%q, %v)", line1, ok)
	}

	// Subsequent reads should return ("", false) immediately without blocking/hanging
	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		line, ok := ir.readLine(ctx)
		cancel()
		if ok || line != "" {
			t.Fatalf("expected ('', false) on EOF, got (%q, %v)", line, ok)
		}
	}
}

func TestUICloseCancellation(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("some content\n"))
	rootCtx := context.Background() // explicitly uncancelled root context

	ir := newInteractiveReader(rootCtx, reader)
	// Calling Close cancels the internal context
	ir.Close()

	// Subsequent readLine on another context should immediately exit/return ""
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	line, ok := ir.readLine(ctx)
	if ok || line != "" {
		t.Fatalf("expected ('', false) after ir.Close(), got (%q, %v)", line, ok)
	}
}

func TestRunInteractiveMenuExitsOnEOF(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe: %v", err)
	}
	_ = w.Close()
	t.Cleanup(func() { _ = r.Close() })

	origStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = origStdin })

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := RunInteractiveMenu(ctx, nil, 1, "v0.0.0-test"); err != nil {
		t.Fatalf("expected nil on stdin EOF, got %v", err)
	}
}
