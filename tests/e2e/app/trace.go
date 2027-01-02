package main

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// Trace only the two directions of forwarded requests in the chaos fixture.
// OutHeader marks transport selection, not receipt by the remote handler.
type headerTrace struct{}
type headerKey struct{}

func (headerTrace) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (headerTrace) HandleConn(context.Context, stats.ConnStats)                       {}
func (headerTrace) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context   { return ctx }
func (headerTrace) HandleRPC(ctx context.Context, event stats.RPCStats) {
	if _, ok := event.(*stats.OutHeader); !ok {
		return
	}
	if header, ok := ctx.Value(headerKey{}).(*atomic.Pointer[time.Time]); ok {
		now := time.Now()
		header.CompareAndSwap(nil, &now)
	}
}

func traceOptions(logger *log.Logger) []grpc.DialOption {
	trace := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		var mid uint64
		switch m := req.(type) {
		case *clusterpb.RequestMessage:
			mid = m.Id
		case *clusterpb.ResponseMessage:
			mid = m.Id
		default:
			return invoke(ctx, method, req, reply, cc, opts...)
		}
		var header atomic.Pointer[time.Time]
		ctx = context.WithValue(ctx, headerKey{}, &header)
		before, start := cc.GetState(), time.Now()
		err := invoke(ctx, method, req, reply, cc, opts...)
		elapsed := time.Since(start)
		first := "none"
		if at := header.Load(); at != nil {
			first = at.Sub(start).String()
		}
		logger.Printf("chaos-rpc method=%s target=%s mid=%d before=%s after=%s header=%s elapsed=%s code=%s",
			method, cc.Target(), mid, before, cc.GetState(), first, elapsed, status.Code(err))
		return err
	}
	return []grpc.DialOption{grpc.WithStatsHandler(headerTrace{}), grpc.WithChainUnaryInterceptor(trace)}
}

// Compose uses service names for addresses, not DNS service policy.
// Leave production clients and non-chaos fixtures unchanged.
func chaosOptions(logger *log.Logger, trace, static bool) []grpc.DialOption {
	var opts []grpc.DialOption
	if trace {
		opts = traceOptions(logger)
	}
	if static {
		opts = append(opts, grpc.WithDisableServiceConfig())
	}
	return opts
}
