//go:build integration

package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCancelEnrollment(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "identity.json")
	cmd := exec.CommandContext(ctx, os.Getenv("GANTRY_TEST_BIN"), "enroll", "-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", path)
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	output, err := cmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	scan := bufio.NewScanner(output)
	require.True(t, scan.Scan())
	assert.Contains(t, scan.Text(), "public request")
	require.NoError(t, cmd.Process.Signal(os.Interrupt))
	require.Error(t, cmd.Wait())
	require.NoError(t, ctx.Err())
	assert.NoFileExists(t, path)
}

func csr(t *testing.T, names ...string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	req, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, key)
	require.NoError(t, err)
	return req
}

func (h *harness) managedHubs() {
	t := h.t
	h.primary, h.secondary = origin(t), origin(t)
	config := strings.NewReplacer("http://127.0.0.1:8080", h.primary, "revision: 1", "revision: 3", "autoMigrate: true", "autoMigrate: false",
		"  mode: managed", "  lifetime: 90s").Replace(file(t, "../examples/local/hub.yaml"))
	config += `
  registrar:
    users: ['oidc:tester']
    clusters: [dev-0]
    actions: [view, enroll]
    applications: ['*']
` + h.oidcSettings()
	config += fmt.Sprintf("\nwakePeers: [%s, %s]\nwakeSecretEnv: GANTRY_WAKE\n", h.primary, h.secondary)
	path := write(t, filepath.Join(h.dir, "managed.yaml"), config)
	var raw [32]byte
	rand.Read(raw[:])
	env := append(h.env, "GANTRY_CA_KEY="+hex.EncodeToString(raw[:]))
	h.start("hub", path, h.primary, env...)
	h.start("hub", path, h.secondary, env...)
	// A new replica with the wrong key cannot fence the working revision.
	path = write(t, filepath.Join(h.dir, "wrong-key.yaml"), strings.Replace(config, "revision: 3", "revision: 4", 1))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	wrong := exec.CommandContext(ctx, h.bin, "hub", "-config", path)
	wrong.Env = append(h.env, "GANTRY_LISTEN=127.0.0.1:0", "GANTRY_CONTROLLER_LISTEN=127.0.0.1:0", "GANTRY_CA_KEY="+strings.Repeat("ab", 32))
	output, err := wrong.CombinedOutput()
	require.Error(t, err)
	require.NoError(t, ctx.Err())
	require.Contains(t, string(output), "cannot open the fleet authority")
	assert.NotContains(t, string(output), strings.Repeat("ab", 32))
	for _, addr := range []string{h.primary, h.secondary} {
		h.do("GET", addr+"/readyz", "", nil, nil, 200)
	}
}

func (h *harness) enroll(id, name string) string {
	t := h.t
	t.Helper()
	path := filepath.Join(h.dir, name+".json")
	cmd := exec.CommandContext(t.Context(), h.bin, "enroll", "-cluster", id, "-out", path, "-trust-domain", "fleet.example.org", "-hub", h.primary)
	cmd.Env = []string{"GANTRY_OPERATOR=" + h.operator}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.NotContains(t, string(out), "PRIVATE KEY")
	assert.NotContains(t, string(out), h.operator)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	return path
}

func managedTLS(t *testing.T, data []byte, id string) *tls.Config {
	t.Helper()
	var doc map[string]string
	require.NoError(t, json.Unmarshal(data, &doc))
	require.Len(t, doc, 3)
	cfg := clientTLS(t, "", doc["ca"])
	pair, err := tls.X509KeyPair([]byte(doc["certificate"]), []byte(doc["key"]))
	require.NoError(t, err)
	require.Len(t, pair.Leaf.URIs, 1)
	require.Equal(t, "spiffe://fleet.example.org/gantry/controller/"+id, pair.Leaf.URIs[0].String())
	require.NotEmpty(t, pair.Leaf.Subject.SerialNumber)
	require.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, pair.Leaf.ExtKeyUsage)
	assert.False(t, pair.Leaf.IsCA)
	cfg.Certificates = []tls.Certificate{pair}
	return cfg
}

func (h *harness) registerManaged(cfg *tls.Config, host, id string, status int) *x509.Certificate {
	h.t.Helper()
	_, res := h.doWithClient(mtlsClient(cfg), "POST", h.controlOrigins[host]+"/api/v1/controller/next", h.tokens[id],
		document{"register": true, "version": "0.1.0-dev"}, nil, status)
	require.Equal(h.t, uint16(tls.VersionTLS13), res.TLS.Version)
	require.NotEmpty(h.t, res.TLS.VerifiedChains)
	return res.TLS.VerifiedChains[0][0]
}

func (h *harness) checkRevocation() {
	t := h.t
	const id = "live-0"
	path := h.enroll(id, "live")
	cfg := managedTLS(t, []byte(file(t, path)), id)
	cluster := h.cluster(id)
	current := cluster["enrollment"].(document)["id"].(string)
	generation := cluster["generation"].(float64)
	require.Equal(t, current, cfg.Certificates[0].Leaf.Subject.SerialNumber)
	api := "/api/v1/clusters/" + id + "/certificates"
	request := document{"confirmCluster": id, "request": csr(t)}
	h.do("POST", h.secondary+api, h.operator, request, nil, 409)
	revoke := document{"confirmCluster": id, "enrollment": current}
	h.do("POST", h.primary+api+"/revoke", h.observer, revoke, nil, 403)
	h.do("POST", h.primary+api+"/revoke", h.operator, document{"confirmCluster": "dev-0", "enrollment": current}, nil, 400)
	// Wait for the held receive to have registered on replica B, then revoke from A.
	req, err := http.NewRequestWithContext(t.Context(), "POST", h.controlOrigins[h.secondary]+"/api/v1/controller/next", strings.NewReader(`{"version":"0.1.0-held"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.tokens[id])
	result := make(chan int, 1)
	go func() {
		res, err := mtlsClient(cfg).Do(req)
		if err != nil {
			result <- 0
			return
		}
		_ = res.Body.Close()
		result <- res.StatusCode
	}()
	require.Eventually(t, func() bool { return h.cluster(id)["version"] == "0.1.0-held" }, 10*time.Second, 100*time.Millisecond)
	h.do("POST", h.primary+api+"/revoke", h.operator, revoke, nil, 200)
	select {
	case status := <-result:
		require.Equal(t, 401, status)
	case <-time.After(10 * time.Second):
		t.Fatal("revocation did not wake the other replica")
	}
	for _, host := range []string{h.primary, h.secondary} {
		h.registerManaged(cfg, host, id, 401)
		h.doWithClient(mtlsClient(cfg), "POST", h.controlOrigins[host]+"/api/v1/controller/certificates/renew", h.tokens[id], request, nil, 401)
	}
	revoked := h.cluster(id)
	assert.Zero(t, revoked["seenAt"])
	assert.Equal(t, generation+1, revoked["generation"])
	assert.Empty(t, revoked["enrollment"].(document)["id"])
	next := managedTLS(t, []byte(file(t, h.enroll(id, "replacement"))), id)
	assert.NotEqual(t, current, next.Certificates[0].Leaf.Subject.SerialNumber)
	h.do("POST", h.secondary+api+"/revoke", h.operator, revoke, nil, 409)
	h.registerManaged(cfg, h.primary, id, 401)
	h.registerManaged(next, h.secondary, id, 200)
	t.Log("cross-replica revocation, held receive, re-enrollment and stale revocation checks passed")
}

func (y *yard) managedController(id, host, storage string) string {
	t := y.t
	cfg := strings.NewReplacer("cluster: dev-0", "cluster: "+id, "https://127.0.0.1:8443", y.controlOrigins[host],
		"  identityFile: /var/lib/gantry/identity.json", storage, "https://example.org/shipping/parcel-tracker.git", y.source,
		"namespace: shipping", "namespace: "+id).Replace(file(t, "../examples/local/controller.yaml"))
	config := write(t, filepath.Join(y.dir, "managed-"+id+strings.TrimPrefix(host, "http://127.0.0.1:")+".yaml"), cfg+"\nkubeconfig: "+y.config+"\n")
	addr := origin(t)
	y.start("controller", config, addr, "GANTRY_DEV_0="+y.tokens[id])
	return addr
}

func (y *yard) checkManaged() {
	t := y.t
	y.managedHubs()
	const base = "/api/v1/clusters/dev-2/certificates"
	raw := csr(t)
	input := document{"confirmCluster": "dev-2", "request": raw}
	y.do("POST", y.primary+base, y.observer, input, nil, 403)
	y.do("POST", y.primary+base, y.tokens["dev-2"], input, nil, 401)
	y.do("POST", y.primary+base, y.operator, document{"confirmCluster": "dev-1", "request": raw}, nil, 400)
	y.do("POST", y.primary+base, y.operator, document{"confirmCluster": "dev-2", "request": csr(t, "hub.example.org")}, nil, 400)
	bad := bytes.Clone(raw)
	bad[len(bad)-1] ^= 1
	y.do("POST", y.primary+base, y.operator, document{"confirmCluster": "dev-2", "request": bad}, nil, 400)
	y.do("POST", y.primary+"/api/v1/controller/certificates/renew", y.tokens["dev-2"], input, nil, 404)
	path := y.enroll("dev-2", "file")
	original := []byte(file(t, path))
	initial := managedTLS(t, original, "dev-2")
	wrong := initial.Clone()
	wrong.MinVersion, wrong.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	y.rejectHandshake(wrong, y.secondary)
	anonymous := initial.Clone()
	anonymous.Certificates = nil
	y.rejectHandshake(anonymous, y.primary)
	y.registerManaged(initial, y.secondary, "dev-0", 401)
	first := y.registerManaged(initial, y.primary, "dev-2", 200)
	other := y.registerManaged(initial, y.secondary, "dev-2", 200)
	assert.False(t, bytes.Equal(first.RawSubjectPublicKeyInfo, other.RawSubjectPublicKeyInfo))
	assert.True(t, bytes.Equal(first.AuthorityKeyId, other.AuthorityKeyId))
	y.doWithClient(mtlsClient(initial), "POST", y.controlOrigins[y.secondary]+"/api/v1/controller/certificates/renew", y.tokens["dev-2"], input, nil, 409)
	y.doWithClient(mtlsClient(initial), "POST", y.controlOrigins[y.primary]+"/api/v1/controller/certificates/renew", y.tokens["dev-2"], document{"confirmCluster": "dev-1", "request": raw}, nil, 400)
	endpoints := []string{y.managedController("dev-2", y.secondary, "  identityFile: "+path)}
	secrets := y.kube.CoreV1().Secrets("control")
	const name = "controller-identity"
	data := []byte(file(t, y.enroll("dev-1", "secret")))
	before := managedTLS(t, data, "dev-1")
	_, err := secrets.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"identity.json": data}}, metav1.CreateOptions{})
	require.NoError(t, err)
	for _, host := range []string{y.primary, y.secondary} {
		endpoints = append(endpoints, y.managedController("dev-1", host, "  secretNamespace: control\n  secretName: "+name))
	}
	y.checkRevocation()
	if strings.HasPrefix(os.Getenv("GANTRY_TEST_DB"), "postgres:") {
		y.testConsole("", "--enrollment")
	}
	t.Log("waiting for real hub, file and concurrent Kubernetes Secret key renewal")
	require.Eventually(t, func() bool {
		for _, id := range []string{"dev-2", "dev-1"} {
			e := y.cluster(id)["enrollment"].(document)
			if int64(e["expires"].(float64)) <= initial.Certificates[0].Leaf.NotAfter.Add(30*time.Second).UnixMilli() {
				return false
			}
		}
		return true
	}, 80*time.Second, time.Second)
	var updated *corev1.Secret
	require.Eventually(t, func() bool {
		updated, err = secrets.Get(t.Context(), name, metav1.GetOptions{})
		return err == nil && !bytes.Equal(data, updated.Data["identity.json"]) && !bytes.Equal([]byte(file(t, path)), original)
	}, 8*time.Second, 200*time.Millisecond)
	rotated := managedTLS(t, []byte(file(t, path)), "dev-2")
	shared := managedTLS(t, updated.Data["identity.json"], "dev-1")
	for _, pair := range [][2]*tls.Config{{initial, rotated}, {before, shared}} {
		a, b := pair[0].Certificates[0].Leaf, pair[1].Certificates[0].Leaf
		assert.Equal(t, a.Subject.SerialNumber, b.Subject.SerialNumber)
		assert.True(t, b.NotAfter.After(a.NotAfter))
		assert.False(t, bytes.Equal(a.RawSubjectPublicKeyInfo, b.RawSubjectPublicKeyInfo))
	}
	y.registerManaged(shared, y.secondary, "dev-1", 200)
	require.Eventually(t, func() bool {
		next := y.registerManaged(rotated, y.primary, "dev-2", 200)
		return !bytes.Equal(first.RawSubjectPublicKeyInfo, next.RawSubjectPublicKeyInfo)
	}, 15*time.Second, time.Second)
	for _, addr := range endpoints {
		y.do("GET", addr+"/readyz", "", nil, nil, 200)
	}
	fleet := y.get()
	var events []string
	ids := map[string]bool{}
	for _, e := range fleet["audit"].([]any) {
		events = append(events, e.(document)["action"].(string))
		id := e.(document)["cluster"].(string) + "/" + e.(document)["id"].(string)
		assert.NotEmpty(t, e.(document)["id"])
		assert.False(t, ids[id], "audit entries need a stable identity")
		ids[id] = true
	}
	for _, action := range []string{"certificate.enrolled", "certificate.renewed", "certificate.revoked"} {
		assert.Contains(t, events, action)
	}
	restricted, _ := y.do("GET", y.primary+"/api/v1/fleet", y.observer, nil, nil, 200)
	view, _ := json.Marshal(restricted)
	assert.NotContains(t, string(view), "enrollment")
	assert.NotContains(t, string(view), "certificate.")
	t.Log("TLS 1.3, operator permissions, signed requests, encrypted HA authority, live server, file and shared Secret renewal passed")
}
