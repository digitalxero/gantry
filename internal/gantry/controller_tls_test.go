package gantry_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gantry/internal/testpki"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCredentials(t *testing.T, host string, adjust func(string, *x509.Certificate)) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, testpki.Issue(root, host, []string{"dev-0", "dev-1"}, adjust))
	return root
}

func testFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return b
}

func controllerConfig(t *testing.T, dir, origin string) string {
	t.Helper()
	return strings.NewReplacer("/etc/gantry-controller-tls", dir, "https://127.0.0.1:8443", origin,
		"listen: 127.0.0.1:8081", "listen: 127.0.0.1:0").Replace(sample(t, "controller"))
}

func TestInvalidLocalControllerCredentials(t *testing.T) {
	t.Setenv("GANTRY_DEV_0", strings.Repeat("z", 40))
	for _, tc := range []struct {
		name    string
		mutate  func(*x509.Certificate)
		replace string
		data    string
	}{
		{name: "wrong cluster", mutate: func(c *x509.Certificate) { c.URIs[0].Path = "/gantry/controller/dev-1" }},
		{name: "wrong trust domain", mutate: func(c *x509.Certificate) { c.URIs[0].Host = "unrelated.example.org" }},
		{name: "no URI", mutate: func(c *x509.Certificate) { c.URIs = nil }},
		{name: "no explicit client usage", mutate: func(c *x509.Certificate) { c.ExtKeyUsage = nil }},
		{name: "no signing usage", mutate: func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageKeyEncipherment }},
		{name: "not yet valid", mutate: func(c *x509.Certificate) { c.NotBefore = time.Now().Add(time.Minute) }},
		{name: "expired", mutate: func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Second) }},
		{name: "missing key", replace: "tls.key"},
		{name: "wrong key", replace: "tls.key", data: "../dev-1/tls.key"},
		{name: "leaf in CA file", replace: "ca.crt", data: "tls.crt"},
		{name: "empty CA file", replace: "ca.crt", data: "empty"},
		{name: "broken certificate", replace: "tls.crt", data: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testCredentials(t, "127.0.0.1", func(id string, c *x509.Certificate) {
				if id == "dev-0" && tc.mutate != nil {
					tc.mutate(c)
				}
			})
			dir := filepath.Join(root, "dev-0")
			if tc.replace != "" {
				name := filepath.Join(dir, tc.replace)
				switch tc.data {
				case "":
					require.NoError(t, os.Remove(name))
				case "empty":
					require.NoError(t, os.WriteFile(name, nil, 0600))
				case "invalid":
					require.NoError(t, os.WriteFile(name, []byte("invalid"), 0600))
				default:
					require.NoError(t, os.WriteFile(name, testFile(t, dir, tc.data), 0600))
				}
			}
			app, err := build(t, "controller", controllerConfig(t, dir, "https://127.0.0.1:8443"))
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err = app.Run(ctx)
			require.ErrorContains(t, err, "controllerTLS")
			assert.NotContains(t, err.Error(), os.Getenv("GANTRY_DEV_0"))
			assert.NotContains(t, err.Error(), "PRIVATE KEY")
		})
	}
}

func TestHubRequiresLocalControllerTLSBeforeStartup(t *testing.T) {
	for _, name := range []string{"GANTRY_OPERATOR", "GANTRY_OBSERVER", "GANTRY_PUSH_SECRET", "GANTRY_DEV_0", "GANTRY_DEV_1", "GANTRY_DEV_2", "GANTRY_LIVE_0"} {
		t.Setenv(name, name+strings.Repeat("x", 32))
	}
	t.Setenv("GANTRY_DATABASE_URL", "postgres://127.0.0.1:1/unused")
	for _, name := range []string{"missing CA", "malformed CA followed by valid CA", "wrong usage", "no SAN", "expired", "mismatched key"} {
		t.Run(name, func(t *testing.T) {
			root := testCredentials(t, "127.0.0.1", func(id string, cert *x509.Certificate) {
				if id != "hub" {
					return
				}
				switch name {
				case "wrong usage":
					cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
				case "no SAN":
					cert.IPAddresses = nil
				case "expired":
					cert.NotAfter = time.Now().Add(-time.Second)
				}
			})
			dir := filepath.Join(root, "hub")
			switch name {
			case "missing CA":
				require.NoError(t, os.Remove(filepath.Join(dir, "ca.crt")))
			case "malformed CA followed by valid CA":
				corrupt := append([]byte("-----BEGIN CERTIFICATE-----\ninvalid\n"), testFile(t, dir, "ca.crt")...)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.crt"), corrupt, 0600))
			case "mismatched key":
				require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), testFile(t, root, "dev-0/tls.key"), 0600))
			}
			app, err := build(t, "hub", strings.ReplaceAll(sample(t, "hub"), "/etc/gantry-controller-tls", dir))
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err = app.Run(ctx)
			require.ErrorContains(t, err, "hub controllerTLS")
			assert.NotContains(t, err.Error(), "PRIVATE KEY")
		})
	}
}

func hubTLS(t *testing.T, root string) *tls.Config {
	t.Helper()
	dir := filepath.Join(root, "hub")
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(testFile(t, dir, "ca.crt")))
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
}

// Only the hub is contacted. No work is queued and this kubeconfig cannot
// reach a cluster, regardless of ambient Kubernetes configuration.
func runTestController(t *testing.T, dir, origin string) {
	t.Helper()
	const kube = `apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test, user: test}
clusters:
- name: test
  cluster: {server: "https://127.0.0.1:1"}
users:
- name: test
  user: {token: unused}
`
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(kube), 0600))
	t.Setenv("GANTRY_DEV_0", strings.Repeat("x", 40))
	t.Setenv("GANTRY_LISTEN", "127.0.0.1:0")
	app, err := build(t, "controller", controllerConfig(t, dir, origin)+"\nkubeconfig: "+path+"\n")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("controller did not stop")
		}
	})
}

func TestControllerWithholdsRequestFromInvalidHub(t *testing.T) {
	for _, name := range []string{"TLS 1.2 only", "no certificate request", "wrong hostname", "untrusted server CA", "missing server usage", "expired server"} {
		t.Run(name, func(t *testing.T) {
			host := "127.0.0.1"
			if name == "wrong hostname" {
				host = "other.example.org"
			}
			root := testCredentials(t, host, func(id string, cert *x509.Certificate) {
				if id == "hub" {
					switch name {
					case "missing server usage":
						cert.ExtKeyUsage = nil
					case "expired server":
						cert.NotAfter = time.Now().Add(-time.Second)
					}
				}
			})
			dir := filepath.Join(root, "dev-0")
			cfg := hubTLS(t, root)
			switch name {
			case "TLS 1.2 only":
				cfg.MinVersion, cfg.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
			case "no certificate request":
				cfg.ClientAuth = tls.NoClientCert
			case "untrusted server CA":
				other := testCredentials(t, host, nil)
				// The correct issuer is present only in the ambient trust store.
				t.Setenv("SSL_CERT_FILE", filepath.Join(root, "dev-1", "ca.crt"))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.crt"), testFile(t, filepath.Join(other, "dev-0"), "ca.crt"), 0600))
			}
			var received atomic.Bool
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Store(true)
				w.WriteHeader(403)
			}))
			closed := make(chan struct{}, 1)
			s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					select {
					case closed <- struct{}{}:
					default:
					}
				}
			}
			s.Config.ErrorLog = log.New(io.Discard, "", 0)
			s.TLS = cfg
			s.StartTLS()
			t.Cleanup(s.Close)
			runTestController(t, dir, s.URL)
			select {
			case <-closed:
				assert.False(t, received.Load(), "controller sent HTTP before mutual authentication")
			case <-time.After(5 * time.Second):
				t.Fatal("no completed connection attempt")
			}
		})
	}
}

func TestControllerReauthenticatesAfterRotationAndDeclinesRedirects(t *testing.T) {
	orig := testCredentials(t, "127.0.0.1", nil)
	next := testCredentials(t, "127.0.0.1", nil)
	dir := filepath.Join(t.TempDir(), "identity")
	require.NoError(t, os.Symlink(filepath.Join(orig, "dev-0"), dir))
	var active atomic.Pointer[tls.Config]
	active.Store(hubTLS(t, orig))
	type received struct {
		uri     string
		tokenOK bool
		state   *tls.ConnectionState
	}
	requests := make(chan received, 1)
	redirect := make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case requests <- received{r.RequestURI, r.Header.Get("Authorization") == "Bearer "+os.Getenv("GANTRY_DEV_0"), r.TLS}:
		case <-t.Context().Done():
			return
		}
		select {
		case <-t.Context().Done():
		case <-redirect:
			w.Header().Set("Location", "/unexpected")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
	}))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS13, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return active.Load(), nil }}
	s.StartTLS()
	t.Cleanup(s.Close)
	runTestController(t, dir, s.URL)
	expect := func(root string) {
		t.Helper()
		select {
		case req := <-requests:
			require.Equal(t, "/api/v1/controller/next", req.uri)
			require.True(t, req.tokenOK)
			require.NotNil(t, req.state)
			assert.GreaterOrEqual(t, req.state.Version, uint16(tls.VersionTLS13))
			assert.False(t, req.state.DidResume)
			require.NotEmpty(t, req.state.VerifiedChains)
			pair, err := tls.LoadX509KeyPair(filepath.Join(root, "dev-0", "tls.crt"), filepath.Join(root, "dev-0", "tls.key"))
			require.NoError(t, err)
			assert.Equal(t, pair.Certificate[0], req.state.VerifiedChains[0][0].Raw)
		case <-time.After(6 * time.Second):
			t.Fatal("no mutually authenticated request reached the hub")
		}
	}
	expect(orig)
	require.NoError(t, os.Symlink(filepath.Join(next, "dev-0"), dir+".new"))
	require.NoError(t, os.Rename(dir+".new", dir))
	active.Store(hubTLS(t, next))
	select {
	case redirect <- struct{}{}:
	case <-time.After(time.Second):
		t.Fatal("test server stopped before redirect")
	}
	expect(next)
}
