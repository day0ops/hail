package stub

import (
	"context"
	"net"
	"net/http"
	"testing"
)

func TestConfigFromEnv(t *testing.T) {
	tests := map[string]struct {
		env     map[string]string
		want    Config
		wantErr bool
	}{
		"defaults": {env: map[string]string{}, want: Config{Port: "8080"}},
		"tls": {
			env:  map[string]string{"PORT": "9000", "TLS_CERT_FILE": "c", "TLS_KEY_FILE": "k"},
			want: Config{Port: "9000", TLS: &TLS{Port: "8443", CertFile: "c", KeyFile: "k"}},
		},
		"tls port": {
			env:  map[string]string{"TLS_PORT": "9443", "TLS_CERT_FILE": "c", "TLS_KEY_FILE": "k"},
			want: Config{Port: "8080", TLS: &TLS{Port: "9443", CertFile: "c", KeyFile: "k"}},
		},
		"cert only": {env: map[string]string{"TLS_CERT_FILE": "c"}, wantErr: true},
		"key only":  {env: map[string]string{"TLS_KEY_FILE": "k"}, wantErr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{"PORT", "TLS_PORT", "TLS_CERT_FILE", "TLS_KEY_FILE"} {
				t.Setenv(k, tc.env[k])
			}
			got, err := ConfigFromEnv()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ConfigFromEnv() = %+v, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ConfigFromEnv(): %v", err)
			}
			if got.Port != tc.want.Port || (got.TLS == nil) != (tc.want.TLS == nil) ||
				(got.TLS != nil && *got.TLS != *tc.want.TLS) {
				t.Errorf("ConfigFromEnv() = %+v (TLS %+v), want %+v (TLS %+v)", got, got.TLS, tc.want, tc.want.TLS)
			}
		})
	}
}

func TestRunFailsOnTakenPort(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	t.Setenv("METRICS_PORT", "0")
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	if err := Run(context.Background(), "test", Config{Port: port}, http.NotFoundHandler()); err == nil {
		t.Fatal("Run on a taken port returned nil")
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	t.Setenv("METRICS_PORT", "0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, "test", Config{Port: "0"}, http.NotFoundHandler()); err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
}
