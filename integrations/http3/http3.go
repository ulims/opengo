// Package http3 serves opengo apps over HTTP/3 using quic-go.
package http3

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"

	"github.com/quic-go/quic-go"
	quichttp3 "github.com/quic-go/quic-go/http3"
	"github.com/ulims/opengo"
)

// ListenAndServe listens on a UDP address until ctx is cancelled. If tlsConfig
// is nil, the app's configured TLS certificate and key files are used.
func ListenAndServe(ctx context.Context, app *opengo.App, addr string, tlsConfig *tls.Config) error {
	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	return Serve(ctx, app, conn, tlsConfig)
}

// Serve takes ownership of conn and serves HTTP/3 using the app's readiness,
// drain delay and shutdown hooks. If tlsConfig is nil, Serve loads the TLS
// certificate and key from the app's server configuration.
func Serve(ctx context.Context, app *opengo.App, conn net.PacketConn, tlsConfig *tls.Config) error {
	defer conn.Close()
	settings := app.ServerSettings()
	if tlsConfig == nil {
		cert, err := tls.LoadX509KeyPair(settings.TLSCertFile, settings.TLSKeyFile)
		if err != nil {
			return err
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
	} else {
		tlsConfig = tlsConfig.Clone()
	}
	if tlsConfig.MaxVersion != 0 && tlsConfig.MaxVersion < tls.VersionTLS13 {
		return errors.New("opengo/http3: HTTP/3 requires TLS 1.3")
	}
	if len(tlsConfig.Certificates) == 0 && tlsConfig.GetCertificate == nil && tlsConfig.GetConfigForClient == nil {
		return errors.New("opengo/http3: TLS certificate is required")
	}
	tlsConfig.MinVersion = max(tlsConfig.MinVersion, tls.VersionTLS13)
	server := &quichttp3.Server{
		Handler:        app,
		TLSConfig:      tlsConfig,
		IdleTimeout:    settings.IdleTimeout,
		MaxHeaderBytes: settings.MaxHeaderBytes,
		Logger:         app.Logger(),
		ConnContext: func(connCtx context.Context, _ *quic.Conn) context.Context {
			return requestContext{Context: connCtx, base: ctx}
		},
	}
	return app.ServeTransport(ctx, func() error {
		app.Logger().Info("http3 server listening", slog.String("addr", conn.LocalAddr().String()))
		return server.Serve(conn)
	}, server.Shutdown)
}

type requestContext struct {
	context.Context
	base context.Context
}

func (c requestContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.base.Value(key)
}
