# HTTP/3 for opengo

This opt-in Go module serves an opengo app over UDP using quic-go. It uses the
app's readiness state, drain delay, shutdown timeout and shutdown hooks. The
core opengo module has no quic-go dependency.

```go
app := opengo.New(opengo.Config{
    Server: opengo.ServerConfig{
        TLSCertFile: "server.crt",
        TLSKeyFile:  "server.key",
    },
})
app.GET("/ping", func(c *opengo.Context) error { return c.String(200, "pong") })

ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()
if err := http3.ListenAndServe(ctx, app, ":443", nil); err != nil {
    log.Fatal(err)
}
```

Import `github.com/ulims/opengo/integrations/http3` for `http3`. Pass a TLS
configuration to supply certificates directly, or use `http3.Serve` with
an existing UDP socket. The integration closes sockets passed to `Serve`
when it returns.

To test with a real HTTP/3 client from this checkout, run `go test ./...`
from `integrations/http3`.
