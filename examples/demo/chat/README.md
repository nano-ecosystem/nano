# Nano WebSocket Chat Demo

A real-time WebSocket chat room server built with [Nano](https://github.com/nano-ecosystem/nano) in roughly 100 lines of Go.

## Prerequisites

- Go 1.26 or later
- A WebSocket-capable web browser

## Running the Demo

```bash
cd examples/demo/chat
go run .
```

Then open `http://localhost:3250/web/` in one or more browser tabs.

To bind only to loopback or choose a different port, run
`go run . --addr 127.0.0.1:3251` and open `http://127.0.0.1:3251/web/`.
The browser connects to `/nano` on the same host and port.

## Operator deployment

Use the [OpenKruise walkthrough](../../operator/README.md) to run this demo in an isolated kind cluster.
The controller manages Pods, not sessions. The [operations guide](https://nanogg.dev/docs/observability_and_operations/)
explains the Services, credentials, rollout checks and limitations.
