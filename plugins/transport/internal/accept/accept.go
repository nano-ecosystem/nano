// Package accept bounds concurrent setup before delivering a stream to Nano.
package accept

import (
	"context"
	"net"
	"sync"
	"time"
)

type listener struct {
	addr        net.Addr
	stop        context.CancelFunc
	done        <-chan struct{}
	ready       chan net.Conn
	wg          sync.WaitGroup
	closeSocket func() error
	once        sync.Once
}

// New takes ownership of the listening endpoint. next must unblock on
// cancellation or closeSocket. setup owns the candidate, closes it on
// error and must obey its context. A stalled consumer holds at most n slots.
func New[T any](addr net.Addr, n int, timeout time.Duration, closeSocket func() error, next func(context.Context) (T, error), setup func(context.Context, T) (net.Conn, error)) net.Listener {
	ctx, stop := context.WithCancel(context.Background())
	l := &listener{addr: addr, stop: stop, done: ctx.Done(), ready: make(chan net.Conn), closeSocket: closeSocket}
	slots := make(chan struct{}, n)
	l.wg.Go(func() {
		for {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			raw, err := next(ctx)
			if err != nil {
				stop()
				return
			}
			l.wg.Go(func() {
				defer func() { <-slots }()
				pending, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				conn, err := setup(pending, raw)
				if err != nil {
					return
				}
				select {
				case l.ready <- conn:
				case <-pending.Done():
					_ = conn.Close()
				}
			})
		}
	})
	return l
}

func (l *listener) Addr() net.Addr { return l.addr }

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ready:
		select {
		case <-l.done:
			_ = c.Close()
			return nil, net.ErrClosed
		default:
			return c, nil
		}
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	err := net.ErrClosed
	l.once.Do(func() {
		l.stop()
		err = l.closeSocket()
		l.wg.Wait()
	})
	return err
}
