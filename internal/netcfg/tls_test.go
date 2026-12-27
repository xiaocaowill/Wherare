package netcfg

import (
	"crypto/tls"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestEnsureCertificateLifecycle(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	info, err := EnsureCertificate(dir, []string{"example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Split(info.CAFingerprint, ":")) != 32 {
		t.Fatalf("invalid CA fingerprint: %q", info.CAFingerprint)
	}
	if !containsString(info.DNSNames, "localhost") ||
		!containsString(info.DNSNames, "example.test") ||
		!containsString(info.IPAddresses, "127.0.0.1") {
		t.Fatalf("missing SANs: dns=%v ips=%v", info.DNSNames, info.IPAddresses)
	}
	if _, err := os.Stat(filepath.Join(dir, "tls", "ca.key")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Join(dir, "tls", "ca.key"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("private key mode = %o", st.Mode().Perm())
		}
	}

	same, err := EnsureCertificate(dir, []string{"example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if same.ServerFingerprint != info.ServerFingerprint || same.CAFingerprint != info.CAFingerprint {
		t.Fatal("certificate was reissued unnecessarily")
	}

	added, err := EnsureCertificate(dir, []string{"example.test", "another.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if added.CAFingerprint != info.CAFingerprint {
		t.Fatal("CA changed when only server SANs changed")
	}
	if added.ServerFingerprint == info.ServerFingerprint {
		t.Fatal("server certificate was not reissued for a new SAN")
	}

	renewed, err := EnsureCertificate(dir, []string{"example.test"}, now.AddDate(1, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if renewed.ServerFingerprint == added.ServerFingerprint {
		t.Fatal("expired server certificate was not reissued")
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestServerTLSConfigAndFetchChains(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	info, err := EnsureCertificate(dir, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ServerTLSConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Certificates) != 1 || len(cfg.Certificates[0].Certificate) != 2 {
		t.Fatalf("server should present leaf and CA certificates: %+v", cfg.Certificates)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tlsLn := tls.NewListener(ln, cfg)
	go func() {
		for {
			conn, err := tlsLn.Accept()
			if err != nil {
				return
			}
			_ = conn.(*tls.Conn).Handshake()
			_ = conn.Close()
		}
	}()
	chain, err := FetchChains(ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := CAFromChain(chain)
	if err != nil {
		t.Fatal(err)
	}
	if Fingerprint(ca) != info.CAFingerprint {
		t.Fatalf("fetched CA fingerprint %s, want %s", Fingerprint(ca), info.CAFingerprint)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	pool, err := CAPoolFromPEM(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	if len(pool.Subjects()) == 0 {
		t.Fatal("CA pool is empty")
	}
	inspected, err := InspectCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.CAFingerprint != info.CAFingerprint || inspected.ServerFingerprint != info.ServerFingerprint {
		t.Fatal("inspection fingerprints differ")
	}
}

func TestCAPoolRejectsInvalidPEM(t *testing.T) {
	if _, err := CAPoolFromPEM([]byte("not a certificate")); err == nil {
		t.Fatal("expected error for invalid PEM")
	}
}

func TestShareURLs(t *testing.T) {
	urls := ShareURLs("0.0.0.0:7443")
	if len(urls) == 0 {
		t.Fatal("no share URLs")
	}
	foundLocalhost := false
	for _, u := range urls {
		if u == "https://localhost:7443" {
			foundLocalhost = true
		}
	}
	if !foundLocalhost {
		t.Fatalf("missing localhost URL: %v", urls)
	}
	if got := ShareURLs("127.0.0.1:7444"); len(got) != 1 || got[0] != "https://127.0.0.1:7444" {
		t.Fatalf("unexpected explicit-host URLs: %v", got)
	}
}
