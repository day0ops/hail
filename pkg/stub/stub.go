// Package stub runs the outside-world stubs (payment-provider, exfil-sink).
// Their API is reached through the egress waypoint, which originates TLS, so
// with TLS configured the API is served only over TLS while plain HTTP keeps
// answering the kubelet's health probes.
package stub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
)

// TLS is the port and PEM certificate and key files the API is served with.
type TLS struct {
	Port     string
	CertFile string
	KeyFile  string
}

// Config is a stub's listeners: Port is plain HTTP, TLS is nil when off.
type Config struct {
	Port string
	TLS  *TLS
}

// ConfigFromEnv reads PORT (default 8080) and, when TLS_CERT_FILE and
// TLS_KEY_FILE are set, TLS_PORT (default 8443). Setting only one of the
// two files is an error.
func ConfigFromEnv() (Config, error) {
	cfg := Config{Port: envOr("PORT", "8080")}
	cert, key := os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE")
	if cert == "" && key == "" {
		return cfg, nil
	}
	if cert == "" || key == "" {
		return Config{}, errors.New("TLS_CERT_FILE and TLS_KEY_FILE must be set together")
	}
	cfg.TLS = &TLS{Port: envOr("TLS_PORT", "8443"), CertFile: cert, KeyFile: key}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// readTimeout bounds a whole request read. Stubs never stream, unlike the
// services httpx.NewServer is shaped for, so a slow body can't hold a
// connection open indefinitely.
const readTimeout = 30 * time.Second

// Servers builds the plain server and, when cfg.TLS is set, the TLS server
// (nil otherwise). With TLS the plain server serves only /healthz and
// /readyz; without it, it also serves h.
func Servers(cfg Config, h http.Handler) (plain, secure *http.Server) {
	if cfg.TLS == nil {
		return newServer(cfg.Port, h), nil
	}
	return newServer(cfg.Port, http.NotFoundHandler()), newServer(cfg.TLS.Port, h)
}

func newServer(port string, h http.Handler) *http.Server {
	srv := httpx.NewServer(":"+port, h, func() bool { return true })
	srv.ReadTimeout = readTimeout
	return srv
}

// Run serves h per cfg, plus /metrics on httpx.MetricsAddr, until ctx is
// done, then shuts every server down. name prefixes log lines. It returns
// the first listen or serve error, or nil after a clean shutdown.
func Run(ctx context.Context, name string, cfg Config, h http.Handler) error {
	plain, secure := Servers(cfg, h)
	metrics := httpx.NewMetricsServer(httpx.MetricsAddr())

	type listener struct {
		srv   *http.Server
		ln    net.Listener
		serve func(net.Listener) error
	}
	listeners := []listener{
		{srv: metrics, serve: metrics.Serve},
		{srv: plain, serve: plain.Serve},
	}
	if secure != nil {
		listeners = append(listeners, listener{srv: secure, serve: func(ln net.Listener) error {
			return secure.ServeTLS(ln, cfg.TLS.CertFile, cfg.TLS.KeyFile)
		}})
	}

	// Bind every port before serving, so a taken port fails startup and the
	// log lines below are true when printed.
	for i := range listeners {
		ln, err := net.Listen("tcp", listeners[i].srv.Addr)
		if err != nil {
			for _, l := range listeners[:i] {
				_ = l.ln.Close()
			}
			return fmt.Errorf("listen %s: %w", listeners[i].srv.Addr, err)
		}
		listeners[i].ln = ln
		log.Printf("%s: listening on %s", name, listeners[i].srv.Addr)
	}

	errc := make(chan error, len(listeners))
	for _, l := range listeners {
		go func() {
			if err := l.serve(l.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("serve %s: %w", l.srv.Addr, err)
			}
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, l := range listeners {
		if err := l.srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("%s: shutdown %s: %v", name, l.srv.Addr, err)
		}
	}
	return runErr
}
