//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gantry/internal/testpki"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type document = map[string]any

// The harness reads and closes the entire body. Return only the metadata
// that the authentication and TLS tests need to inspect.
type responseInfo struct {
	TLS     *tls.ConnectionState
	Close   bool
	Cookies []*http.Cookie
}

type harness struct {
	link                                                     databaseLink
	partial                                                  string
	oidcURL                                                  string
	idp                                                      *issuer
	primaryProcess                                           *exec.Cmd
	t                                                        *testing.T
	dir, bin, primary, secondary, operator, observer, secret string
	tokens                                                   map[string]string
	controlOrigins                                           map[string]string
	env                                                      []string
}

func origin(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { assert.NoError(t, ln.Close()) }()
	return "http://" + ln.Addr().String()
}
func key() string { return rand.Text() + rand.Text() }

func (h *harness) start(mode, file, addr string, env ...string) *exec.Cmd {
	h.t.Helper()
	log, err := os.CreateTemp(h.dir, mode+"-*.log")
	require.NoError(h.t, err)
	cmd := exec.Command(h.bin, mode, "-config", file)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.dir, "GANTRY_LISTEN=" + strings.TrimPrefix(addr, "http://")}, env...)
	if mode == "hub" {
		controlAddr := strings.TrimPrefix(origin(h.t), "http://")
		h.controlOrigins[addr] = "https://" + controlAddr
		cmd.Env = append(cmd.Env, "GANTRY_CONTROLLER_LISTEN="+controlAddr)
	}
	cmd.Stderr, cmd.Stdout = log, log
	require.NoError(h.t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	h.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		var waitErr error
		select {
		case waitErr = <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			waitErr = <-done
		}
		// The recovery scenario deliberately kills one replica.
		if waitErr != nil {
			var exit *exec.ExitError
			if assert.ErrorAs(h.t, waitErr, &exit) {
				assert.Equal(h.t, -1, exit.ExitCode())
			}
		}
		_ = log.Close()
		content, readErr := os.ReadFile(log.Name())
		assert.NoError(h.t, readErr)
		assert.False(h.t, bytes.Contains(content, []byte("WARNING: DATA RACE")), "race detector reported concurrent access in %s", mode)
		if h.t.Failed() {
			h.t.Logf("%s output\n%s", mode, content[max(0, len(content)-3200):])
		}
	})
	for range 400 {
		select {
		case err := <-done:
			h.t.Fatalf("%s stopped during startup: %v", mode, err)
		default:
		}
		resp, err := http.Get(addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return cmd
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatalf("%s did not start", mode)
	return nil
}

func file(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db := os.Getenv("GANTRY_TEST_DB")
	require.NotEmpty(t, db, "use task integration with an isolated database")
	h := &harness{t: t, dir: t.TempDir(), bin: os.Getenv("GANTRY_TEST_BIN"), primary: origin(t), secondary: origin(t), operator: key(), observer: key(), secret: key(), tokens: map[string]string{}}
	db = h.link.open(t, db)
	h.env = []string{"GANTRY_DATABASE_URL=" + db, "GANTRY_OPERATOR=" + h.operator, "GANTRY_OBSERVER=" + h.observer, "GANTRY_PUSH_SECRET=" + h.secret, "GANTRY_WAKE=" + key()}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_EC2_METADATA_DISABLED"} {
		h.env = append(h.env, k+"="+os.Getenv(k))
	}
	for _, id := range []string{"dev-0", "dev-1", "dev-2", "live-0"} {
		h.tokens[id] = key()
		h.env = append(h.env, "GANTRY_"+strings.ToUpper(strings.ReplaceAll(id, "-", "_"))+"="+h.tokens[id])
	}
	config := strings.ReplaceAll(testpki.ExternalConfig(file(t, "../examples/local/hub.yaml")), "http://127.0.0.1:8080", h.primary)
	h.controlOrigins = make(map[string]string)
	h.issueIdentities()
	config = strings.ReplaceAll(config, "/etc/gantry-controller-tls", h.identity("hub"))
	config = strings.Replace(config, "\nusers:\n", analysisApp+"users:\n", 1)
	h.partial = key()
	h.env = append(h.env, "GANTRY_PARTIAL="+h.partial)
	config = strings.Replace(config, "\nusers:\n", "\nusers:\n  limited:\n    tokenEnv: GANTRY_PARTIAL\n", 1)
	config = strings.Replace(config, "\nroles:\n", `
roles:
  limited:
    users: ['user:limited']
    clusters: [dev-0]
    applications: [tracking]
    actions: [view, preview, upgrade]
`, 1)
	config = strings.Replace(config, "autoMigrate: true", "autoMigrate: false", 1)
	config += "\nupdates: { mode: disabled }\n"
	config += fmt.Sprintf("\nwakePeers: [%s, %s]\nwakeSecretEnv: GANTRY_WAKE\n", h.primary, h.secondary)
	config += h.oidc() + h.samlConfig()
	path := write(t, filepath.Join(h.dir, "hub.yaml"), config)
	h.primaryProcess = h.start("hub", path, h.primary, h.env...)
	h.start("hub", path, h.secondary, h.env...)
	return h
}

func (h *harness) do(method, endpoint, token string, body any, headers map[string]string, want int) (document, responseInfo) {
	h.t.Helper()
	return h.doWithClient(http.DefaultClient, method, endpoint, token, body, headers, want)
}

func (h *harness) doWithClient(client *http.Client, method, endpoint, token string, body any, headers map[string]string, want int) (document, responseInfo) {
	h.t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(h.t, err)
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(raw))
	require.NoError(h.t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	require.NoError(h.t, err)
	defer func() { assert.NoError(h.t, res.Body.Close()) }()
	data, err := io.ReadAll(res.Body)
	require.NoError(h.t, err)
	require.Equalf(h.t, want, res.StatusCode, "%s %s returned %s", method, req.URL.Path, data[:min(len(data), 400)])
	var out document
	if len(data) > 0 && data[0] == '{' {
		require.NoError(h.t, json.Unmarshal(data, &out))
	}
	return out, responseInfo{TLS: res.TLS, Close: res.Close, Cookies: res.Cookies()}
}

func (h *harness) get() document {
	h.t.Helper()
	v, _ := h.do("GET", h.primary+"/api/v1/fleet", h.operator, nil, nil, 200)
	return v
}
func (h *harness) post(path string, data any, status int) document {
	h.t.Helper()
	out, _ := h.do("POST", h.primary+"/api/v1/"+path, h.operator, data, nil, status)
	return out
}
func (h *harness) cluster(id string) document {
	h.t.Helper()
	for _, c := range h.get()["clusters"].([]any) {
		if c.(document)["id"] == id {
			return c.(document)
		}
	}
	h.t.Fatalf("cluster %s missing", id)
	return nil
}
func (h *harness) label(k, v string) {
	h.t.Helper()
	body := document{"labelVersion": h.cluster("dev-2")["labelVersion"], "changes": document{k: v}}
	h.do("PATCH", h.primary+"/api/v1/clusters/dev-2/labels", h.operator, body, nil, 200)
	h.do("PATCH", h.secondary+"/api/v1/clusters/dev-2/labels", h.operator, body, nil, 409)
}

func (h *harness) accessAndReview() {
	t := h.t
	h.do("GET", h.primary+"/api/v1/fleet", "", nil, nil, 401)
	h.do("GET", h.primary+"/api/v1/fleet", h.tokens["dev-0"], nil, nil, 401)
	h.do("POST", h.primary+"/api/v1/controller/next", h.operator, document{}, nil, 404)
	v, _ := h.do("GET", h.primary+"/api/v1/fleet", h.observer, nil, nil, 200)
	require.Len(t, v["clusters"], 3)
	assert.Len(t, v["applications"], 1)
	assert.NotContains(t, v["applications"], "gateway")
	for _, c := range v["clusters"].([]any) {
		assert.Empty(t, c.(document)["actions"])
	}
	// A hidden application answers like an unknown one and shares no policy.
	scope := "selector: {environment: dev}"
	h.do("POST", h.primary+"/api/v1/targets", h.observer, document{"application": "tracking", "selector": scope}, nil, 200)
	hidden, _ := h.do("POST", h.primary+"/api/v1/targets", h.observer, document{"application": "gateway", "selector": scope}, nil, 400)
	unknown, _ := h.do("POST", h.primary+"/api/v1/targets", h.observer, document{"application": "absent", "selector": scope}, nil, 400)
	assert.Equal(t, unknown, hidden)
	headers := map[string]string{"Origin": h.primary}
	_, res := h.do("POST", h.primary+"/api/v1/login", h.operator, document{}, headers, 200)
	require.Len(t, res.Cookies, 1)
	cookie := res.Cookies[0]
	assert.True(t, cookie.HttpOnly)
	headers["Cookie"] = cookie.Name + "=" + cookie.Value
	h.do("GET", h.secondary+"/api/v1/fleet", "", nil, headers, 200)
	h.do("POST", h.primary+"/api/v1/plans", "", document{}, map[string]string{"Cookie": headers["Cookie"]}, 403)
	h.do("POST", h.secondary+"/api/v1/logout", "", document{}, headers, 200)
	h.do("GET", h.primary+"/api/v1/fleet", "", nil, headers, 401)
	h.checkLogin()
	h.checkSAML()
	req := document{"application": "tracking", "revision": strings.Repeat("a", 40), "selector": "selector: {environment: dev}"}
	h.do("POST", h.primary+"/api/v1/plans", h.observer, req, nil, 403)
	h.post("plans", document{"application": "tracking", "revision": "main", "selector": "selector: {environment: dev}"}, 400)
	h.post("targets", document{"selector": "selector: {}"}, 400)
	targets := h.post("targets", document{"selector": "selector: {environment: dev, team: shipping}"}, 200)
	assert.Len(t, targets["targets"], 2)
	p := h.post("plans", req, 200)
	require.Len(t, p["targets"], 3)
	h.label("environment", "qa")
	h.post("plans/"+p["id"].(string)+"/approve", document{}, 409)
	assert.Empty(t, h.get()["jobs"])
	h.label("environment", "dev")
	// Approval must also reject an ABA label change, even when IDs match again.
	h.post("plans/"+p["id"].(string)+"/approve", document{}, 409)
	req["application"] = "gateway"
	req["selector"] = "selector: {cluster: live-0}"
	p = h.post("plans", req, 200)
	url := "plans/" + p["id"].(string) + "/approve"
	h.post(url, document{}, 409)
	h.simultaneousApprovals(url, p["id"].(string))
	h.writerRecovery(url, p["id"].(string))
	claim, _ := h.control(h.secondary, "live-0", "next", document{"version": "0.1.0"}, 200)
	require.Equal(t, "live-0", claim["cluster"])
	ticket := document{"seq": claim["seq"], "lease": claim["lease"]}
	h.control(h.primary, "live-0", "renew", ticket, 200)
	h.control(h.primary, "dev-0", "renew", ticket, 409)
	check := document{"lease": claim["lease"], "seq": claim["seq"], "objects": []string{"ConfigMap/live-0/gateway"}}
	h.control(h.primary, "dev-1", "prepare", check, 409)
	check["strategy"] = "ab"
	h.control(h.primary, "live-0", "prepare", check, 409)
	delete(check, "strategy")
	h.control(h.primary, "live-0", "prepare", check, 200)
	h.control(h.primary, "live-0", "progress", document{"lease": claim["lease"], "seq": claim["seq"], "action": "promote"}, 409)
	ticket["result"] = document{"success": true, "code": "applied", "inputHash": strings.Repeat("1", 64), "manifestHash": strings.Repeat("2", 64), "objects": []string{"ConfigMap/live-0/other"}}
	h.control(h.primary, "live-0", "ack", ticket, 409)
	ticket["result"] = document{"success": false, "code": "test_declined"}
	client := mtlsClient(clientTLS(t, h.identity("live-0"), file(t, filepath.Join(h.identity("live-0"), "ca.crt"))))
	replayHeaders := map[string]string{"X-Gantry-Ack-Replay": "allow"}
	h.doWithClient(client, "POST", h.controlOrigins[h.primary]+"/api/v1/controller/ack", h.tokens["live-0"], ticket, replayHeaders, 200)
	h.doWithClient(client, "POST", h.controlOrigins[h.secondary]+"/api/v1/controller/ack", h.tokens["live-0"], ticket, replayHeaders, 200)
	h.control(h.primary, "live-0", "ack", ticket, 409)
	ticket["result"] = document{"success": false, "code": "different"}
	h.doWithClient(client, "POST", h.controlOrigins[h.secondary]+"/api/v1/controller/ack", h.tokens["live-0"], ticket, replayHeaders, 409)
	endpoint := h.primary + "/api/v1/releases/" + claim["release"].(string)
	h.do("GET", endpoint+"?targets=true", h.observer, nil, nil, 404)
	view, _ := h.do("GET", endpoint, h.operator, nil, nil, 200)
	assert.Nil(t, view["validatedMs"].(document)["all"])
	assert.EqualValues(t, 1, view["failed"])
	assert.NotContains(t, view, "targets")
	assert.Empty(t, h.cluster("live-0")["installed"])
	assert.Equal(t, []any{"gateway"}, h.cluster("live-0")["incomplete"])
}

func (h *harness) push(before, after, secret, delivery string, status int) document {
	h.t.Helper()
	payload := document{"repository": document{"full_name": "shipping/parcel-tracker"}, "ref": "refs/heads/main", "before": before, "after": after}
	raw, err := json.Marshal(payload)
	require.NoError(h.t, err)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	headers := map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil)), "X-GitHub-Event": "push", "X-GitHub-Delivery": delivery}
	v, _ := h.do("POST", h.primary+"/api/v1/hooks/github/tracking", "", payload, headers, status)
	return v
}

func (h *harness) waitFor(ctx context.Context, predicate func(document) bool) document {
	h.t.Helper()
	for ctx.Err() == nil {
		fleet := h.get()
		if predicate(fleet) {
			return fleet
		}
		time.Sleep(200 * time.Millisecond)
	}
	h.t.Fatal("timed out waiting for fleet state")
	return nil
}

// The first worker stops renewing and the issuing hub is killed. The
// remaining hub must redeliver the same release before any later job.
func (h *harness) recoverAfterLoss() {
	t := h.t
	queue := func(sha string) document {
		review := h.post("plans", document{"application": "gateway", "revision": strings.Repeat(sha, 40), "selector": "selector: {cluster: live-0}"}, 200)
		return h.post("plans/"+review["id"].(string)+"/approve", document{"confirmProduction": true}, 200)
	}
	claim := func() document {
		v, _ := h.control(h.primary, "live-0", "next", document{"version": "0.1.0"}, 200)
		return v
	}
	ack := func(job document, expected int) {
		r := document{"seq": job["seq"], "lease": job["lease"], "result": document{"success": false, "code": "test_declined"}}
		h.control(h.primary, "live-0", "ack", r, expected)
	}
	first := queue("b")
	lost := claim()
	require.Equal(t, first["release"], lost["release"])
	require.NoError(t, h.primaryProcess.Process.Kill())
	h.primary = h.secondary
	second := queue("c")
	require.Nil(t, claim(), "the second worker should wait for the current lease")
	reclaimed := claim()
	require.NotNil(t, reclaimed)
	assert.Equal(t, first["release"], reclaimed["release"])
	assert.Equal(t, lost["seq"], reclaimed["seq"])
	assert.NotEqual(t, lost["lease"], reclaimed["lease"])
	ack(lost, 409)
	ack(reclaimed, 200)
	next := claim()
	require.Equal(t, second["release"], next["release"])
	ack(next, 200)
	t.Log("lost hub and worker recovered in FIFO order, stale receipt rejected")
}
