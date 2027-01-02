package accept

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// A stalled negotiation must neither block another peer nor cause
// unbounded acceptance when callers stop consuming ready streams.
func TestLimits(t *testing.T) {
	input := make(chan int)
	live := make(chan int, 3)
	stop := make(chan struct{})
	next := func(ctx context.Context) (int, error) {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case v := <-input:
			return v, nil
		}
	}
	setup := func(ctx context.Context, v int) (net.Conn, error) {
		live <- v
		if v != 2 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c, p := net.Pipe()
		_ = p.Close()
		return c, nil
	}
	l := New(&net.TCPAddr{}, 2, 5*time.Second, func() error { close(stop); return nil }, next, setup)
	for i := 1; i <= 2; i++ {
		input <- i
		if <-live != i {
			t.Fatal("setup order")
		}
	}
	select {
	case input <- 3:
		t.Fatal("pending cap exceeded")
	case <-time.After(25 * time.Millisecond):
	}
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	input <- 3
	if <-live != 3 {
		t.Fatal("did not reuse slot")
	}
	result := make(chan error, 1)
	go func() { _, err := l.Accept(); result <- err }()
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	<-stop
	if !errors.Is(<-result, net.ErrClosed) || !errors.Is(l.Close(), net.ErrClosed) {
		t.Fatal("listener remained open")
	}
}

func TestAbandonedStream(t *testing.T) {
	raw, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	input := make(chan net.Conn, 1)
	input <- raw
	l := New(&net.TCPAddr{}, 1, 25*time.Millisecond, func() error { return nil }, func(ctx context.Context) (net.Conn, error) {
		select {
		case conn := <-input:
			return conn, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, func(_ context.Context, c net.Conn) (net.Conn, error) { return c, nil })
	defer func() { _ = l.Close() }()
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	_, err := peer.Read(make([]byte, 1))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("stream was not closed: %v", err)
	}
}
