package gantry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// caFile is exclusively the peer trust bundle. Neither browser roots nor the
// system roots used by Git and identity providers participate in this channel.
type controllerTLSConfig struct {
	Mode        string `yaml:"mode"`
	TrustDomain string `yaml:"trustDomain"`
	// Hub-managed authority and leaf settings.
	KeyEnv     string        `yaml:"keyEnv"`
	ServerName string        `yaml:"serverName"`
	Lifetime   time.Duration `yaml:"lifetime"`
	// A managed controller persists one identity in its own Secret or file.
	IdentityFile    string `yaml:"identityFile"`
	SecretName      string `yaml:"secretName"`
	SecretNamespace string `yaml:"secretNamespace"`
	// Externally issued identities.
	CAFile   string `yaml:"caFile"`
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
}

func (f controllerTLSConfig) managed() bool { return f.Mode == "managed" }

func (f *controllerTLSConfig) validate(hub bool) error {
	if len(validation.IsDNS1123Subdomain(f.TrustDomain)) != 0 {
		return errors.New("controllerTLS.trustDomain must be a DNS name")
	}
	hasFiles := f.CAFile != "" || f.CertFile != "" || f.KeyFile != ""
	if f.Mode == "" {
		f.Mode = "managed"
		if hasFiles {
			// Existing file-based installations keep their explicit trust anchors.
			f.Mode = "external"
		}
	}
	serverOpts := f.ServerName != "" || f.KeyEnv != "" || f.Lifetime != 0
	clientOpts := f.IdentityFile != "" || f.SecretName != "" || f.SecretNamespace != ""
	if f.managed() {
		if hasFiles || hub && clientOpts || !hub && serverOpts {
			return errors.New("controllerTLS settings conflict with the selected mode or workload")
		}
		if hub {
			if net.ParseIP(f.ServerName) == nil && len(validation.IsDNS1123Subdomain(f.ServerName)) != 0 {
				return errors.New("managed controllerTLS.serverName must be the controller endpoint DNS name or IP")
			}
			if f.KeyEnv == "" {
				f.KeyEnv = "GANTRY_CA_KEY"
			}
			if f.Lifetime == 0 {
				f.Lifetime = 24 * time.Hour
			}
			if f.Lifetime < 90*time.Second || f.Lifetime > 7*24*time.Hour {
				return errors.New("controllerTLS.lifetime must be between 90s and 168h")
			}
			return nil
		}
		if f.IdentityFile != "" {
			if f.SecretName != "" || f.SecretNamespace != "" || !filepath.IsAbs(f.IdentityFile) || filepath.Clean(f.IdentityFile) != f.IdentityFile || f.IdentityFile == "/" {
				return errors.New("use one absolute managed identityFile or a dedicated Kubernetes Secret")
			}
		} else if !nameOK(f.SecretNamespace) || len(validation.IsDNS1123Subdomain(f.SecretName)) != 0 {
			return errors.New("managed controllerTLS requires identityFile or secretName and secretNamespace")
		}
		return nil
	}
	if f.Mode != "external" || serverOpts || clientOpts {
		return errors.New("choose controllerTLS mode managed or external and configure only that mode")
	}
	for _, path := range []string{f.CAFile, f.CertFile, f.KeyFile} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
			return errors.New("controllerTLS requires absolute caFile, certFile and keyFile paths")
		}
	}
	if f.CAFile == f.CertFile || f.CAFile == f.KeyFile || f.CertFile == f.KeyFile {
		return errors.New("controllerTLS file paths must be distinct")
	}
	return nil
}

func signingLeaf(leaf *x509.Certificate, role x509.ExtKeyUsage) bool {
	return !leaf.IsCA && (leaf.KeyUsage == 0 || leaf.KeyUsage&x509.KeyUsageDigitalSignature != 0) &&
		slices.Contains(leaf.ExtKeyUsage, role)
}

func (f controllerTLSConfig) clusterID(leaf *x509.Certificate) string {
	if !signingLeaf(leaf, x509.ExtKeyUsageClientAuth) || len(leaf.URIs) != 1 {
		return ""
	}
	id, ok := strings.CutPrefix(leaf.URIs[0].String(), "spiffe://"+f.TrustDomain+"/gantry/controller/")
	if !ok || !nameOK(id) {
		return ""
	}
	return id
}

func hubCertificate(leaf *x509.Certificate) bool {
	return signingLeaf(leaf, x509.ExtKeyUsageServerAuth) && len(leaf.DNSNames)+len(leaf.IPAddresses) > 0
}

type controllerCredentials struct {
	files   controllerTLSConfig
	cluster string // Empty on the hub.
	last    atomic.Pointer[tlsMaterial]
	issuer  atomic.Pointer[fleetAuthority]
}

type tlsMaterial struct {
	hashes      [3][sha256.Size]byte
	keyPair     tls.Certificate
	peers       *x509.CertPool
	authorities []*x509.Certificate
}

func validNow(c *x509.Certificate, now time.Time) bool {
	return !now.Before(c.NotBefore) && now.Before(c.NotAfter)
}

// Read the mounted files at every handshake and readiness check. Reuse parsed
// immutable material only when all three inputs still match. An unreadable,
// mismatched or expired replacement must never revive cached credentials.
func (c *controllerCredentials) load() (*tlsMaterial, error) {
	if c.files.managed() {
		m := c.last.Load()
		if c.cluster == "" {
			if current := c.issuer.Load(); current != nil {
				m = current.server
			}
		}
		if m == nil {
			return nil, errors.New("managed controller identity unavailable")
		}
		return m.checked(time.Now())
	}
	var files [3][]byte
	var hashes [3][sha256.Size]byte
	for i, path := range []string{c.files.CertFile, c.files.KeyFile, c.files.CAFile} {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		files[i], hashes[i] = data, sha256.Sum256(data)
	}
	m := c.last.Load()
	if m == nil || hashes != m.hashes {
		var err error
		m, err = c.parse(files[0], files[1], files[2])
		if err != nil {
			return nil, err
		}
		m.hashes = hashes
		c.last.Store(m)
	}
	return m.checked(time.Now())
}

func (m *tlsMaterial) checked(now time.Time) (*tlsMaterial, error) {
	if !validNow(m.keyPair.Leaf, now) {
		return nil, errors.New("controllerTLS certificate is outside its validity period")
	}
	if !slices.ContainsFunc(m.authorities, func(cert *x509.Certificate) bool { return validNow(cert, now) }) {
		return nil, errors.New("controllerTLS.caFile contains no currently valid authorities")
	}
	return m, nil
}

func (c *controllerCredentials) parse(cert, key, bundle []byte) (*tlsMaterial, error) {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, errors.New("controllerTLS requires a matching certificate chain and private key")
	}
	if c.cluster == "" {
		if !hubCertificate(pair.Leaf) {
			return nil, errors.New("controllerTLS requires a signing certificate with serverAuth and a DNS or IP SAN")
		}
	} else if c.files.clusterID(pair.Leaf) != c.cluster {
		return nil, errors.New("controllerTLS requires a signing certificate with clientAuth and a single URI SAN matching this cluster")
	}
	m := &tlsMaterial{keyPair: pair, peers: x509.NewCertPool()}
	for rest := bytes.TrimSpace(bundle); len(rest) > 0; {
		block, tail := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" || !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) || bytes.Count(rest[:len(rest)-len(tail)], []byte("-----BEGIN ")) != 1 {
			return nil, errors.New("controllerTLS.caFile must contain only PEM CA certificates")
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !ca.IsCA || ca.KeyUsage != 0 && ca.KeyUsage&x509.KeyUsageCertSign == 0 {
			return nil, errors.New("invalid authority in controllerTLS.caFile")
		}
		m.peers.AddCert(ca)
		m.authorities = append(m.authorities, ca)
		rest = bytes.TrimSpace(tail)
	}
	return m, nil
}

func (cfg *hubConfig) authenticatedCluster(state *tls.ConnectionState) string {
	if state == nil || state.Version < tls.VersionTLS13 || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return ""
	}
	id := cfg.ControllerTLS.clusterID(state.VerifiedChains[0][0])
	if cfg.Clusters[id] == nil {
		return ""
	}
	return id
}

func (c *controllerCredentials) serverConfig(cfg *hubConfig) *tls.Config {
	base := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		ClientAuth:             tls.RequireAndVerifyClientCert,
		SessionTicketsDisabled: true,
		NextProtos:             []string{"http/1.1"},
		VerifyConnection: func(state tls.ConnectionState) error {
			if cfg.authenticatedCluster(&state) == "" {
				return errors.New("unrecognized controller identity")
			}
			return nil
		},
	}
	server := base.Clone()
	server.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		m, err := c.load()
		if err != nil {
			return nil, err
		}
		config := base.Clone()
		config.Certificates = []tls.Certificate{m.keyPair}
		config.ClientCAs = m.peers
		return config, nil
	}
	return server
}

var errControllerTLS = errors.New("controller mutual TLS handshake failed")

// A hub restart can reset or stall a connection before either side has
// judged the other's certificate. That says nothing about trust, so report
// it as an unreachable hub and let the next attempt decide. A rejected
// certificate, a protocol alert or a peer that is not speaking TLS stays a
// handshake failure.
func interruptedHandshake(err error) bool {
	if errors.Is(err, errControllerTLS) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var network *net.OpError
	return errors.As(err, &network) && (network.Op == "dial" || network.Op == "read" || network.Op == "write")
}

func (c *controllerCredentials) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	m, err := c.load()
	if err != nil {
		return nil, err
	}
	// A valid HTTPS server can omit CertificateRequest. Withhold the token
	// and request body unless the hub actually negotiated client auth.
	presented := false
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 5 * time.Second},
		Config: &tls.Config{
			MinVersion:             tls.VersionTLS13,
			RootCAs:                m.peers,
			SessionTicketsDisabled: true,
			NextProtos:             []string{"http/1.1"},
			GetClientCertificate: func(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
				if err := req.SupportsCertificate(&m.keyPair); err != nil {
					return nil, err
				}
				presented = true
				return &m.keyPair, nil
			},
			VerifyConnection: func(state tls.ConnectionState) error {
				if len(state.VerifiedChains) == 0 || !hubCertificate(state.VerifiedChains[0][0]) {
					return errControllerTLS
				}
				return nil
			},
		},
	}
	// tls.Dialer derives ServerName from addr and verifies its DNS or IP SAN.
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		if interruptedHandshake(err) {
			return nil, err
		}
		return nil, errControllerTLS
	}
	if !presented {
		_ = conn.Close()
		return nil, errControllerTLS
	}
	return conn, nil
}

func (c *controllerCredentials) client() *http.Client {
	return &http.Client{
		Timeout: holdDuration + 10*time.Second, CheckRedirect: noRedirect,
		Transport: &http.Transport{
			DialTLSContext:    c.dial,
			DialContext:       func(context.Context, string, string) (net.Conn, error) { return nil, errControllerTLS },
			DisableKeepAlives: true,
		},
	}
}
