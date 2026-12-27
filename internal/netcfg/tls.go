package netcfg

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	caCertFile     = "ca.crt"
	caKeyFile      = "ca.key"
	serverCertFile = "server.crt"
	serverKeyFile  = "server.key"
)

type CertInfo struct {
	CAFingerprint     string
	ServerFingerprint string
	DNSNames          []string
	IPAddresses       []string
	CAExpiresAt       time.Time
	ServerExpiresAt   time.Time
}

func TLSDir(dataDir string) string { return filepath.Join(dataDir, "tls") }

func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	hexStr := strings.ToUpper(hex.EncodeToString(sum[:]))
	var parts []string
	for i := 0; i < len(hexStr); i += 2 {
		parts = append(parts, hexStr[i:i+2])
	}
	return strings.Join(parts, ":")
}

func LANAddresses() ([]net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []net.IP
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		// Skip link-local and multicast addresses; loopback is added explicitly.
		if ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			continue
		}
		key := ip.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ip)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, nil
}

func requiredSAN(extraHosts []string) ([]string, []net.IP) {
	dnsSet := map[string]bool{"localhost": true}
	ipSet := map[string]net.IP{
		"127.0.0.1": net.ParseIP("127.0.0.1"),
		"::1":       net.ParseIP("::1"),
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		dnsSet[strings.ToLower(host)] = true
	}
	if ips, err := LANAddresses(); err == nil {
		for _, ip := range ips {
			ipSet[ip.String()] = ip
		}
	}
	for _, h := range extraHosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			ipSet[ip.String()] = ip
			continue
		}
		dnsSet[strings.ToLower(h)] = true
	}
	dns := make([]string, 0, len(dnsSet))
	for h := range dnsSet {
		dns = append(dns, h)
	}
	sort.Strings(dns)
	ips := make([]net.IP, 0, len(ipSet))
	ipStrings := make([]string, 0, len(ipSet))
	for s := range ipSet {
		ipStrings = append(ipStrings, s)
	}
	sort.Strings(ipStrings)
	for _, s := range ipStrings {
		ips = append(ips, ipSet[s])
	}
	return dns, ips
}

// EnsureCertificate creates the CA and server certificate when needed. The
// server certificate is reissued automatically when it is near expiry or when
// current hostname/LAN addresses are not covered by its SANs.
func EnsureCertificate(dataDir string, extraHosts []string, now time.Time) (CertInfo, error) {
	dir := TLSDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CertInfo{}, fmt.Errorf("create tls directory: %w", err)
	}
	caCert, caKey, err := loadOrCreateCA(dir, now)
	if err != nil {
		return CertInfo{}, err
	}
	dns, ips := requiredSAN(extraHosts)
	needIssue := true
	serverCert, err := loadCertificate(filepath.Join(dir, serverCertFile))
	if err == nil {
		nowUTC := now.UTC()
		notAfter := serverCert.NotAfter
		if nowUTC.AddDate(0, 0, 30).Before(notAfter) &&
			serverCert.CheckSignatureFrom(caCert) == nil &&
			certCovers(serverCert, dns, ips) {
			needIssue = false
		}
	}
	if needIssue {
		serverCert, err = issueServerCert(dir, caCert, caKey, dns, ips, now)
		if err != nil {
			return CertInfo{}, err
		}
	}
	return CertInfo{
		CAFingerprint:     Fingerprint(caCert),
		ServerFingerprint: Fingerprint(serverCert),
		DNSNames:          append([]string(nil), dns...),
		IPAddresses:       ipStrings(ips),
		CAExpiresAt:       caCert.NotAfter,
		ServerExpiresAt:   serverCert.NotAfter,
	}, nil
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func certCovers(cert *x509.Certificate, dns []string, ips []net.IP) bool {
	for _, name := range dns {
		if err := cert.VerifyHostname(name); err != nil {
			return false
		}
	}
	for _, ip := range ips {
		if !containsIP(cert.IPAddresses, ip) {
			return false
		}
	}
	return true
}

func containsIP(list []net.IP, want net.IP) bool {
	for _, ip := range list {
		if ip.Equal(want) {
			return true
		}
	}
	return false
}

func loadOrCreateCA(dir string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPath := filepath.Join(dir, caCertFile)
	keyPath := filepath.Join(dir, caKeyFile)
	cert, err := loadCertificate(certPath)
	if err == nil {
		key, err := loadECKey(keyPath)
		if err != nil {
			return nil, nil, fmt.Errorf("load CA key: %w", err)
		}
		if now.Before(cert.NotAfter) {
			return cert, key, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Wherare Server CA", Organization: []string{"Wherare"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create CA certificate: %w", err)
	}
	if err := writePEM(certPath, "CERTIFICATE", der, 0o600); err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal CA key: %w", err)
	}
	if err := writePEM(keyPath, "PRIVATE KEY", keyDER, 0o600); err != nil {
		return nil, nil, err
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, fmt.Errorf("parse CA certificate: %w", err)
	}
	return parsed, key, nil
}

func issueServerCert(dir string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, dns []string, ips []net.IP, now time.Time) (*x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate server key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	commonName := "wherare-server"
	if len(dns) > 0 {
		for _, d := range dns {
			if d != "localhost" {
				commonName = d
				break
			}
		}
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"Wherare"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create server certificate: %w", err)
	}
	if err := writePEM(filepath.Join(dir, serverCertFile), "CERTIFICATE", der, 0o600); err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal server key: %w", err)
	}
	if err := writePEM(filepath.Join(dir, serverKeyFile), "PRIVATE KEY", keyDER, 0o600); err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse server certificate: %w", err)
	}
	return cert, nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	if n.Sign() == 0 {
		n.SetInt64(1)
	}
	return n, nil
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	data := pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", filepath.Base(path), err)
	}
	return nil
}

func loadCertificate(path string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("invalid certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse certificate: %w", err)
	}
	return cert, nil
}

func loadECKey(path string) (*ecdsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid private key PEM")
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := keyAny.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not ECDSA")
	}
	return key, nil
}

// ServerTLSConfig loads the certificate chain (leaf followed by CA) and key.
func ServerTLSConfig(dataDir string) (*tls.Config, error) {
	dir := TLSDir(dataDir)
	certPEM, err := os.ReadFile(filepath.Join(dir, serverCertFile))
	if err != nil {
		return nil, fmt.Errorf("read server certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, serverKeyFile))
	if err != nil {
		return nil, fmt.Errorf("read server key: %w", err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, caCertFile))
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load server key pair: %w", err)
	}
	caBlock, _ := pem.Decode(caPEM)
	if caBlock == nil {
		return nil, errors.New("invalid CA certificate PEM")
	}
	// Including the CA allows `wherare join` to display the CA fingerprint
	// before deciding whether to trust it.
	pair.Certificate = append(pair.Certificate, caBlock.Bytes)
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pair},
	}, nil
}

func CAPoolFromPEM(caPEM []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("no valid CA certificate in PEM")
	}
	return pool, nil
}

// FetchChains fetches the certificate chain presented by a server without
// validating it. The caller must compare the CA fingerprint before trusting it.
func FetchChains(addr string, timeout time.Duration) ([]*x509.Certificate, error) {
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // explicit TOFU flow before pinning
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		return nil, fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close()
	chain := conn.ConnectionState().PeerCertificates
	if len(chain) == 0 {
		return nil, errors.New("server presented no certificates")
	}
	return chain, nil
}

func CAFromChain(chain []*x509.Certificate) (*x509.Certificate, error) {
	if len(chain) == 0 {
		return nil, errors.New("empty certificate chain")
	}
	for i := len(chain) - 1; i >= 0; i-- {
		if chain[i].IsCA {
			return chain[i], nil
		}
	}
	return nil, errors.New("server did not send its CA certificate; cannot verify fingerprint")
}

// InspectCertificate reads the current CA and server certificates without
// issuing anything.
func InspectCertificate(dataDir string) (CertInfo, error) {
	dir := TLSDir(dataDir)
	caCert, err := loadCertificate(filepath.Join(dir, caCertFile))
	if err != nil {
		return CertInfo{}, fmt.Errorf("load CA certificate: %w", err)
	}
	serverCert, err := loadCertificate(filepath.Join(dir, serverCertFile))
	if err != nil {
		return CertInfo{}, fmt.Errorf("load server certificate: %w", err)
	}
	return CertInfo{
		CAFingerprint:     Fingerprint(caCert),
		ServerFingerprint: Fingerprint(serverCert),
		DNSNames:          append([]string(nil), serverCert.DNSNames...),
		IPAddresses:       ipStrings(serverCert.IPAddresses),
		CAExpiresAt:       caCert.NotAfter,
		ServerExpiresAt:   serverCert.NotAfter,
	}, nil
}

// ShareURLs returns user-facing https URLs for a listen address. When bound to
// a wildcard address, localhost and every LAN address are included.
func ShareURLs(listen string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(h string) {
		if h == "" {
			return
		}
		u := "https://" + net.JoinHostPort(h, port)
		if !seen[u] {
			seen[u] = true
		}
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		add("localhost")
		if name, err := os.Hostname(); err == nil {
			add(name)
		}
		if ips, err := LANAddresses(); err == nil {
			for _, ip := range ips {
				add(ip.String())
			}
		}
	} else {
		add(host)
	}
	out := make([]string, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}
