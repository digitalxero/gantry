//go:build integration

package integration_test

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gantry/internal/testpki"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (h *harness) identity(id string) string { return filepath.Join(h.dir, "pki", id) }

func (h *harness) issueIdentities() {
	ids := []string{"dev-0", "dev-1", "dev-2", "live-0", "unregistered", "expired", "cn-only", "ambiguous", "wrong-domain", "wrong-usage", "no-usage", "query", "not-signing"}
	require.NoError(h.t, testpki.Issue(h.identity(""), "127.0.0.1", ids, func(id string, cert *x509.Certificate) {
		switch id {
		case "hub", "dev-0", "dev-1", "dev-2", "live-0", "unregistered":
			return
		}
		cert.Subject.CommonName = "dev-0"
		cert.URIs[0].Path = "/gantry/controller/dev-0"
		switch id {
		case "cn-only":
			cert.URIs = nil
		case "ambiguous":
			cert.URIs = append(cert.URIs, &url.URL{Scheme: "spiffe", Host: "fleet.example.org", Path: "/gantry/controller/dev-1"})
		case "wrong-domain":
			cert.URIs[0].Host = "other.example.org"
		case "expired":
			cert.NotAfter = time.Now().Add(-30 * time.Second)
		case "wrong-usage":
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		case "no-usage":
			cert.ExtKeyUsage = nil
		case "not-signing":
			cert.KeyUsage = x509.KeyUsageKeyEncipherment
		case "query":
			cert.URIs[0].RawQuery = "role=extra"
		}
	}))
}

func clientTLS(t *testing.T, dir, roots string) *tls.Config {
	t.Helper()
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM([]byte(roots)))
	// Offer session resumption and keep-alive so the test verifies the hub's
	// policy independently of the controller transport.
	cfg := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13, ClientSessionCache: tls.NewLRUClientSessionCache(2)}
	if dir != "" {
		pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
		require.NoError(t, err)
		// Send the test identity even when its issuer is not advertised.
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &pair, nil }
	}
	return cfg
}

func mtlsClient(cfg *tls.Config) *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 30 * time.Second}
}

func (h *harness) control(host, id, op string, body any, want int) (document, responseInfo) {
	h.t.Helper()
	dir := h.identity(id)
	cfg := clientTLS(h.t, dir, file(h.t, filepath.Join(dir, "ca.crt")))
	out, resp := h.doWithClient(mtlsClient(cfg), "POST", h.controlOrigins[host]+"/api/v1/controller/"+op, h.tokens[id], body, nil, want)
	require.NotNil(h.t, resp.TLS)
	assert.GreaterOrEqual(h.t, resp.TLS.Version, uint16(tls.VersionTLS13))
	assert.NotEmpty(h.t, resp.TLS.VerifiedChains)
	assert.False(h.t, resp.TLS.DidResume)
	assert.True(h.t, resp.Close)
	return out, resp
}

func (h *harness) rejectHandshake(cfg *tls.Config, host string) {
	h.t.Helper()
	req, err := http.NewRequest("POST", h.controlOrigins[host]+"/api/v1/controller/next", strings.NewReader("{}"))
	require.NoError(h.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.tokens["dev-0"])
	resp, err := mtlsClient(cfg).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
		h.t.Fatalf("unexpected HTTP response on rejected connection: %s", resp.Status)
	}
	var uerr *url.Error
	require.ErrorAs(h.t, err, &uerr)
	require.False(h.t, uerr.Timeout(), "TLS rejection must not time out")
}

func (h *harness) checkMTLS() {
	t := h.t
	register := document{"version": "0.1.0", "register": true}
	roots := file(t, filepath.Join(h.identity("dev-0"), "ca.crt"))
	valid := clientTLS(t, h.identity("dev-0"), roots)
	foreign := t.TempDir()
	require.NoError(t, testpki.Issue(foreign, "127.0.0.1", []string{"dev-0", "live-0"}, nil))
	for _, host := range []string{h.primary, h.secondary} {
		h.control(host, "live-0", "next", register, 200)
		h.rejectHandshake(clientTLS(t, "", roots), host)
		legacy := valid.Clone()
		legacy.MinVersion, legacy.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		h.rejectHandshake(legacy, host)
		h.rejectHandshake(clientTLS(t, filepath.Join(foreign, "dev-0"), roots), host)
		for _, id := range []string{"unregistered", "cn-only", "ambiguous", "wrong-domain", "expired", "wrong-usage", "no-usage", "query", "not-signing"} {
			h.rejectHandshake(clientTLS(t, h.identity(id), roots), host)
		}
		h.doWithClient(mtlsClient(valid), "GET", h.controlOrigins[host]+"/api/v1/fleet", h.operator, nil, nil, 404)
		for _, op := range []string{"next", "renew", "prepare", "progress", "samples", "ack"} {
			path := "/api/v1/controller/" + op
			headers := map[string]string{"X-Forwarded-Client-Cert": "URI=spiffe://fleet.example.org/gantry/controller/dev-1"}
			h.do("POST", host+path, h.tokens["dev-1"], register, headers, 404)
			for _, token := range []string{"", h.operator, h.tokens["dev-1"]} {
				h.doWithClient(mtlsClient(valid), "POST", h.controlOrigins[host]+path, token, register, headers, 401)
			}
		}
		// A TLS listener may send a bare HTTP 400 to a plaintext request.
		insecure := strings.Replace(h.controlOrigins[host], "https://", "http://", 1)
		h.do("POST", insecure+"/api/v1/controller/next", "", register, nil, 400)
	}
	t.Log("both hub replicas enforced TLS 1.3, trusted controller identities and matching tokens on every controller operation")
	h.rotateHubTLS(foreign, register)
}

func (h *harness) rotateHubTLS(replacement string, register document) {
	t := h.t
	hub := h.identity("hub")
	bundle, keyFile, certFile := filepath.Join(hub, "ca.crt"), filepath.Join(hub, "tls.key"), filepath.Join(hub, "tls.crt")
	oldCAs, oldCert, oldKey := file(t, bundle), file(t, certFile), file(t, keyFile)
	newCAs := file(t, filepath.Join(replacement, "hub", "ca.crt"))
	newRoots := file(t, filepath.Join(replacement, "live-0", "ca.crt"))
	allRoots := file(t, filepath.Join(h.identity("live-0"), "ca.crt")) + newRoots
	oldID := clientTLS(t, h.identity("live-0"), allRoots)
	newID := clientTLS(t, filepath.Join(replacement, "live-0"), allRoots)
	accept := func(cfg *tls.Config) responseInfo {
		t.Helper()
		_, res := h.doWithClient(mtlsClient(cfg), "POST", h.controlOrigins[h.primary]+"/api/v1/controller/next", h.tokens["live-0"], register, nil, 200)
		assert.True(t, res.Close)
		assert.False(t, res.TLS.DidResume)
		return res
	}
	// Overlap peer roots, switch leaves, then retire both old authorities.
	write(t, bundle, oldCAs+newCAs)
	original := accept(oldID).TLS.PeerCertificates[0]
	accept(newID)
	write(t, keyFile, file(t, filepath.Join(replacement, "hub", "tls.key")))
	h.do("GET", h.primary+"/readyz", "", nil, nil, 503)
	h.rejectHandshake(oldID, h.primary)
	write(t, certFile, file(t, filepath.Join(replacement, "hub", "tls.crt")))
	h.do("GET", h.primary+"/readyz", "", nil, nil, 200)
	assert.False(t, original.Equal(accept(newID).TLS.PeerCertificates[0]))
	accept(oldID)
	write(t, bundle, newCAs)
	h.rejectHandshake(oldID, h.primary)
	accept(clientTLS(t, filepath.Join(replacement, "live-0"), newRoots))
	write(t, bundle, oldCAs)
	write(t, certFile, oldCert)
	write(t, keyFile, oldKey)
	h.control(h.primary, "live-0", "next", register, 200)
	t.Log("hub rejected a mismatched key, rotated credentials with overlapping CA bundles and retired the old client CA without restart")
}
