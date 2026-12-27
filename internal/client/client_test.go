package client

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wherare/internal/netcfg"
	"wherare/internal/protocol"
)

func startTLSServer(t *testing.T, dir string, handler http.Handler) string {
	t.Helper()
	cfg, err := netcfg.ServerTLSConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	tlsLn := tls.NewListener(ln, cfg)
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return "https://" + ln.Addr().String()
}

func TestPinnedTLSClient(t *testing.T) {
	dir := t.TempDir()
	if _, err := netcfg.EnsureCertificate(dir, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, "tls", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_ = json.NewEncoder(w).Encode(protocol.Health{Name: "wherare", Version: "test", Protocol: 1})
		case "/api/v1/me":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"bad session","current_version":7}}`))
		default:
			http.NotFound(w, r)
		}
	})
	baseURL := startTLSServer(t, dir, handler)
	cl, err := New(baseURL, caPEM, "token")
	if err != nil {
		t.Fatal(err)
	}
	health, err := cl.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.Name != "wherare" || health.Protocol != 1 {
		t.Fatalf("health = %+v", health)
	}
	_, err = cl.Me(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %v", err)
	}
	if apiErr.StatusCode != 401 || apiErr.Code != "unauthenticated" ||
		apiErr.CurrentVersion != 7 || apiErr.Message != "bad session" {
		t.Fatalf("api error = %+v", apiErr)
	}

	// A different CA must not be accepted.
	otherDir := t.TempDir()
	if _, err := netcfg.EnsureCertificate(otherDir, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	otherCA, err := os.ReadFile(filepath.Join(otherDir, "tls", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	bad, err := New(baseURL, otherCA, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Health(context.Background()); err == nil {
		t.Fatal("client accepted an unrelated CA")
	}
}

func TestClientRejectsPlainHTTPAndInvalidCA(t *testing.T) {
	if _, err := New("http://127.0.0.1:7443", []byte("x"), ""); err == nil {
		t.Fatal("plain HTTP URL should be rejected")
	}
	if _, err := New("https://127.0.0.1:7443", []byte("not a CA"), ""); err == nil {
		t.Fatal("invalid CA should be rejected")
	}
}

func TestDoNoContent(t *testing.T) {
	dir := t.TempDir()
	if _, err := netcfg.EnsureCertificate(dir, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, "tls", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/logout" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer t" {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	cl, err := New(startTLSServer(t, dir, handler), caPEM, "t")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
}
