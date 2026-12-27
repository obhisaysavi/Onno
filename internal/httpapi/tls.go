package httpapi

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
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// TLSMode identifies how the Onno hub secures transport traffic.
type TLSMode string

// Supported TLS deployment modes (spec/05-security.md §4).
const (
	TLSModeSelfSigned TLSMode = "self-signed"
	TLSModeAuto       TLSMode = "auto-tls"
	TLSModeProxy      TLSMode = "behind-proxy"
	TLSModeInsecure   TLSMode = "insecure-http"
)

// ErrPlaintextRefused is returned when attempting plaintext HTTP on a non-loopback address without --allow-insecure-http.
var ErrPlaintextRefused = errors.New("refusing plaintext HTTP on non-loopback address without --allow-insecure-http")

// TLSConfig configures hub TLS and reverse-proxy trust.
type TLSConfig struct {
	ListenAddr        string
	DataDir           string
	Domain            string
	BehindProxy       bool
	TrustedProxies    []string
	AllowInsecureHTTP bool
	Now               func() time.Time
}

// ParseTrustedProxies parses a list of CIDR strings or single IP addresses into netip.Prefix entries.
func ParseTrustedProxies(raw []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(raw))
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			if strings.Contains(p, "/") {
				pfx, err := netip.ParsePrefix(p)
				if err != nil {
					return nil, fmt.Errorf("invalid trusted proxy CIDR %q: %w", p, err)
				}
				prefixes = append(prefixes, pfx)
				continue
			}
			addr, err := netip.ParseAddr(p)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy IP %q: %w", p, err)
			}
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr, bits))
		}
	}
	return prefixes, nil
}

// IsLoopbackListenAddr reports whether listenAddr binds strictly to loopback (127.0.0.1, ::1, or localhost).
func IsLoopbackListenAddr(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		host = listenAddr
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.IsLoopback()
}

// ResolveTLSMode validates the TLS configuration and returns the effective TLSMode.
func ResolveTLSMode(cfg TLSConfig) (TLSMode, error) {
	if cfg.Domain != "" && cfg.BehindProxy {
		return "", errors.New("cannot combine --domain (auto-TLS) with --behind-proxy")
	}
	if cfg.Domain != "" {
		return TLSModeAuto, nil
	}
	if cfg.BehindProxy {
		if !IsLoopbackListenAddr(cfg.ListenAddr) && !cfg.AllowInsecureHTTP {
			return "", fmt.Errorf("%w: --behind-proxy must listen on loopback (e.g. 127.0.0.1:8080) unless --allow-insecure-http is set", ErrPlaintextRefused)
		}
		return TLSModeProxy, nil
	}
	if cfg.AllowInsecureHTTP {
		return TLSModeInsecure, nil
	}
	return TLSModeSelfSigned, nil
}

// ValidatePlaintextAllowed checks whether plaintext HTTP is permitted on listenAddr.
func ValidatePlaintextAllowed(listenAddr string, allowInsecureHTTP bool) error {
	if IsLoopbackListenAddr(listenAddr) || allowInsecureHTTP {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrPlaintextRefused, listenAddr)
}

// PublicKeyFingerprintSHA256 returns the lowercase hex SHA-256 digest of the certificate's SPKI public key.
func PublicKeyFingerprintSHA256(cert *x509.Certificate) (string, error) {
	if cert == nil {
		return "", errors.New("nil certificate")
	}
	der, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return "", fmt.Errorf("marshal public key: %w", err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// EnsureSelfSignedCert loads or generates a self-signed TLS certificate in certDir.
// If the private key (hub.key) already exists, renewal ALWAYS reuses the same private key
// so client public-key pins never break (spec/05-security.md §4).
func EnsureSelfSignedCert(certDir string, nowFn func() time.Time) (tls.Certificate, string, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("create cert dir: %w", err)
	}
	keyPath := filepath.Join(certDir, "hub.key")
	certPath := filepath.Join(certDir, "hub.crt")

	privKey, err := loadOrCreateECDSAKey(keyPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}

	now := nowFn().UTC()
	if existingCert, err := loadCertificateFile(certPath); err == nil {
		// Reuse existing certificate if valid for at least 30 more days and matches the persisted key.
		if now.After(existingCert.NotBefore.Add(-time.Minute)) && now.Add(30*24*time.Hour).Before(existingCert.NotAfter) {
			if pubMatch(existingCert, &privKey.PublicKey) {
				tlsCert, err := tls.LoadX509KeyPair(certPath, keyPath)
				if err == nil {
					fp, err := PublicKeyFingerprintSHA256(existingCert)
					return tlsCert, fp, err
				}
			}
		}
	}

	// Generate (or renew) self-signed certificate using the SAME persisted private key.
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("generate serial: %w", err)
	}
	hostname, _ := os.Hostname()
	dnsNames := []string{"localhost"}
	if hostname != "" && hostname != "localhost" {
		dnsNames = append(dnsNames, hostname)
	}
	ipAddrs := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	ipAddrs = append(ipAddrs, DiscoverLANIPs()...)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "Onno Self-Hosted Hub",
			Organization: []string{"Onno"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddrs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &privKey.PublicKey, privKey)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("create self-signed cert: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("write cert file: %w", err)
	}

	parsed, err := x509.ParseCertificate(derBytes)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("parse generated cert: %w", err)
	}
	tlsCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("load generated keypair: %w", err)
	}
	fp, err := PublicKeyFingerprintSHA256(parsed)
	return tlsCert, fp, err
}

func loadOrCreateECDSAKey(keyPath string) (*ecdsa.PrivateKey, error) {
	if raw, err := os.ReadFile(keyPath); err == nil { //nolint:gosec // keyPath is under hub dataDir.
		block, _ := pem.Decode(raw)
		if block != nil {
			if k, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
				return k, nil
			}
			if kAny, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
				if k, ok := kAny.(*ecdsa.PrivateKey); ok {
					return k, nil
				}
			}
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ecdsa key: %w", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal ecdsa key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		return nil, fmt.Errorf("write key file: %w", err)
	}
	return key, nil
}

func loadCertificateFile(certPath string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(certPath) //nolint:gosec // certPath is under hub dataDir.
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid cert PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func pubMatch(cert *x509.Certificate, pub *ecdsa.PublicKey) bool {
	certPub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return false
	}
	return certPub.Equal(pub)
}

// DiscoverLANIPs returns sorted non-loopback, non-link-local IPv4 addresses on active interfaces,
// prioritizing RFC1918 private LAN addresses so second devices on the same network can connect easily.
func DiscoverLANIPs() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	seen := make(map[string]net.IP)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
				continue
			}
			seen[v4.String()] = v4
		}
	}
	ips := make([]net.IP, 0, len(seen))
	for _, ip := range seen {
		ips = append(ips, ip)
	}
	sort.Slice(ips, func(i, j int) bool {
		pi := ips[i].IsPrivate()
		pj := ips[j].IsPrivate()
		if pi != pj {
			return pi
		}
		return ips[i].String() < ips[j].String()
	})
	return ips
}

// AdvertisedLANURLs computes reachable non-loopback hub URLs for connecting a second device.
// Returns nil when the hub listens strictly on loopback.
func AdvertisedLANURLs(listenAddr string, mode TLSMode, domain string) []string {
	if mode == TLSModeAuto && strings.TrimSpace(domain) != "" {
		return []string{"https://" + strings.TrimSpace(domain)}
	}
	if IsLoopbackListenAddr(listenAddr) {
		return nil
	}
	scheme := "https"
	if mode == TLSModeProxy || mode == TLSModeInsecure {
		scheme = "http"
	}
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return nil
	}
	host = strings.TrimSpace(host)
	isWildcard := host == "" || host == "0.0.0.0" || host == "::"
	if !isWildcard {
		return []string{fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, port))}
	}
	ips := DiscoverLANIPs()
	urls := make([]string, 0, len(ips))
	for _, ip := range ips {
		urls = append(urls, fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(ip.String(), port)))
	}
	return urls
}

// BuildAutoTLSConfig configures Let's Encrypt ACME auto-TLS via autocert.
func BuildAutoTLSConfig(domain, cacheDir string) (*tls.Config, *autocert.Manager, error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create acme cache dir: %w", err)
	}
	mgr := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domain),
		Cache:      autocert.DirCache(cacheDir),
	}
	tlsCfg := mgr.TLSConfig()
	tlsCfg.MinVersion = tls.VersionTLS12
	return tlsCfg, mgr, nil
}
