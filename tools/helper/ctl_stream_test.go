package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type stalledStream struct {
	closed      chan struct{}
	readStarted chan struct{}
	closeOnce   sync.Once
	readOnce    sync.Once
}

func newStalledStream() *stalledStream {
	return &stalledStream{closed: make(chan struct{}), readStarted: make(chan struct{})}
}

func (s *stalledStream) Read([]byte) (int, error) {
	s.readOnce.Do(func() { close(s.readStarted) })
	<-s.closed
	return 0, io.EOF
}

func (s *stalledStream) Write(p []byte) (int, error) { return len(p), nil }

func (s *stalledStream) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func TestStreamCtlTimeoutClosesStalledConnection(t *testing.T) {
	const timeout = 40 * time.Millisecond
	stream := newStalledStream()
	ctl := newStreamCtlWithTimeout("stalled test", func(context.Context) (io.ReadWriteCloser, error) {
		return stream, nil
	}, timeout)

	start := time.Now()
	if _, err := ctl.Version(); err == nil {
		t.Fatal("a controller pipe that never responds must time out")
	}
	elapsed := time.Since(start)
	select {
	case <-stream.readStarted:
	default:
		t.Fatal("request did not reach the blocked response read")
	}
	select {
	case <-stream.closed:
	default:
		t.Fatal("timeout did not close the stalled connection")
	}
	if elapsed > time.Second {
		t.Fatalf("controller call returned too late: %v", elapsed)
	}
}

func TestStreamCtlTimeoutAppliesWhileOpening(t *testing.T) {
	const timeout = 40 * time.Millisecond
	openCalled := false
	ctl := newStreamCtlWithTimeout("blocked open test", func(ctx context.Context) (io.ReadWriteCloser, error) {
		openCalled = true
		<-ctx.Done()
		return nil, ctx.Err()
	}, timeout)

	start := time.Now()
	if _, err := ctl.Version(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("opening should stop at the request deadline, got %v", err)
	}
	if !openCalled {
		t.Fatal("request did not invoke the connection opener")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("blocked connection opener returned too late: %v", elapsed)
	}
}
