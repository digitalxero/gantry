package gantry_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gantry/internal/gantry"
	"gantry/internal/testpki"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func build(t *testing.T, mode, config string) (gantry.Runtime, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0600))
	return gantry.New().WithArgs(mode, "-config", path).Build(t.Context())
}
func sample(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../examples/local", file+".yaml"))
	require.NoError(t, err)
	return testpki.ExternalConfig(string(b))
}

func TestCheck(t *testing.T) {
	for _, file := range []string{"hub", "controller"} {
		t.Run(file, func(t *testing.T) {
			app, err := build(t, "check", sample(t, file))
			require.NoError(t, err)
			assert.NoError(t, app.Run(t.Context()))
		})
	}
}

func TestUnsafeConfiguration(t *testing.T) {
	hub := sample(t, "hub")
	controller := sample(t, "controller")
	for _, tc := range []struct {
		name, config, old, new string
	}{
		{"no production flag", hub, "production: false", ""},
		{"reserved label", hub, "team: shipping", "cluster: other"},
		{"implicit numeric inventory label", hub, "team: shipping", "rack: 003"},
		{"implicit boolean inventory label", hub, "team: shipping", "rack: false"},
		{"duplicate inventory label", hub, "team: shipping", "team: alpha, team: beta"},
		{"empty selector", hub, "selector: { environment: dev }", "selector: {}"},
		{"implicit numeric selector", hub, "selector: { environment: dev }", "selector: { rack: 3 }"},
		{"duplicate rule", hub, "selector: { environment: dev }", "selector: { rack: a, rack: b }"},
		{"reused token", hub, "GANTRY_DEV_0", "GANTRY_DEV_1"},
		{"database credential reused for login", hub, "GANTRY_OPERATOR", "GANTRY_DATABASE_URL"},
		{"shared oidc secret", hub, "users:", "oidc: {issuer: https://id.example.org, clientID: hub, clientSecretEnv: GANTRY_OPERATOR}\nusers:"},
		{"privileged wildcard action", hub, "view, deploy, labels, preview, upgrade", "'*'"},
		{"missing grant scope", hub, "clusters: ['*']", ""},
		{"unknown app", hub, "applications: [tracking]", "applications: [unregistered]"},
		{"unknown group", hub, "groups: [development]", "groups: [test]"},
		{"unknown option", hub, "autoMigrate: true", "allowAll: true"},
		{"missing epoch", hub, "revision: 1", "revision: 0"},
		{"insecure origin", hub, "http://127.0.0.1:8080", "http://fleet.example.org"},
		{"shared controller listener", hub, "127.0.0.1:8443", "127.0.0.1:8080"},
		{"invalid controller listener", hub, "127.0.0.1:8443", "127.0.0.1"},
		{"missing hub CA", hub, "caFile: /etc/gantry-controller-tls/ca.crt", ""},
		{"invalid trust domain", hub, "trustDomain: fleet.example.org", "trustDomain: fleet.example.org/tenant"},
		{"plaintext loopback hub", controller, "https://127.0.0.1:8443", "http://127.0.0.1:8443"},
		{"plaintext remote hub", controller, "https://127.0.0.1:8443", "http://hub.example.org"},
		{"embedded hub credentials", controller, "https://127.0.0.1:8443", "https://u@hub.example.org"},
		{"path in hub URL", controller, "https://127.0.0.1:8443", "https://hub.example.org/path"},
		{"insecure mode", controller, "controllerTLS:", "controllerTLS:\n  insecureSkipVerify: true"},
		{"version downgrade", hub, "controllerTLS:", "controllerTLS:\n  minVersion: 1.2"},
		{"relative key path", controller, "/etc/gantry-controller-tls/tls.key", "./tls.key"},
		{"duplicate cert paths", controller, "/etc/gantry-controller-tls/tls.crt", "/etc/gantry-controller-tls/ca.crt"},
		{"missing trust domain", controller, "trustDomain: fleet.example.org", ""},
		{"missing client certificate", controller, "certFile: /etc/gantry-controller-tls/tls.crt", ""},
		{"embedded credentials", controller, "https://example.org", "https://user@example.org"},
		{"insecure Git transport", controller, "https://example.org", "http://example.org"},
		{"invalid ref", controller, "refs/heads/main", "main"},
		{"hidden ref", controller, "refs/heads/main", "refs/heads/data/.hidden"},
		{"lock ref", controller, "refs/heads/main", "refs/heads/test.lock/nested"},
		{"trailing query", controller, "https://example.org/shipping/parcel-tracker.git", "https://example.org/shipping/parcel-tracker.git?"},
		{"chart outside tree", controller, "chart: chart", "chart: ../chart"},
		{"values outside tree", controller, "defaults.yaml", "../secrets.yaml"},
		{"unfinished label reference", controller, "defaults.yaml", "'values/{environment.yaml'"},
		{"stray closing brace", controller, "defaults.yaml", "'values/environment}.yaml'"},
		{"backslash in values path", controller, "defaults.yaml", `'values\dev.yaml'`},
		{"floating candidate", controller, "kind: Controller", "kind: Controller\nupgrade:\n  namespace: control\n  deployment: app\n  container: main\n  candidates:\n    1.0.0: {image: 'gantry:latest', binary: /gantry, sha256: invalid}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, tc.config, tc.old)
			r, err := build(t, "check", strings.Replace(tc.config, tc.old, tc.new, 1))
			require.Error(t, err)
			assert.Nil(t, r)
		})
	}
	for _, bad := range []string{"", hub + "\n---\n" + hub, "kind: Unknown\n", controller + "wrongKey: true\n"} {
		_, err := build(t, "check", bad)
		assert.Error(t, err)
	}
	_, err := build(t, "hub", controller)
	assert.Error(t, err)
	_, err = build(t, "controller", hub)
	assert.Error(t, err)
}

func TestBuilderDoesNotInheritPreviousGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	hub := sample(t, "hub")
	builder := gantry.New().WithArgs("check", "-config", path)
	require.NoError(t, os.WriteFile(path, []byte(hub), 0600))
	_, err := builder.Build(t.Context())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(strings.Split(hub, "\nroles:")[0]), 0600))
	r, err := builder.Build(t.Context())
	require.Error(t, err)
	assert.Nil(t, r)
}

func TestSecretSeparation(t *testing.T) {
	for _, name := range []string{"GANTRY_OPERATOR", "GANTRY_OBSERVER", "GANTRY_PUSH_SECRET", "GANTRY_DEV_0", "GANTRY_DEV_1", "GANTRY_DEV_2", "GANTRY_LIVE_0"} {
		t.Setenv(name, name+strings.Repeat("x", 32))
	}
	t.Setenv("GANTRY_DATABASE_URL", "postgres://localhost/gantry")
	cfg := sample(t, "hub")
	_, err := build(t, "hub", cfg)
	require.NoError(t, err)
	t.Setenv("GANTRY_DEV_0", os.Getenv("GANTRY_OPERATOR"))
	_, err = build(t, "hub", cfg)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), os.Getenv("GANTRY_OPERATOR"))
	t.Setenv("GANTRY_DEV_0", "short")
	_, err = build(t, "controller", sample(t, "controller"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "short")
}

func TestDatabaseCommands(t *testing.T) {
	for _, mode := range []string{"migrate", "check-db"} {
		t.Run(mode, func(t *testing.T) {
			_, err := build(t, mode, sample(t, "controller"))
			require.ErrorContains(t, err, "expected a Hub")
			cfg := sample(t, "hub")
			t.Setenv("GANTRY_OPERATOR", "")
			t.Setenv("GANTRY_DATABASE_URL", "")
			run, err := build(t, mode, cfg)
			require.NoError(t, err)
			require.ErrorContains(t, run.Run(t.Context()), "GANTRY_DATABASE_URL")
			t.Setenv("GANTRY_DATABASE_URL", "unknown://gantry:should-stay-private@invalid.example/gantry")
			err = run.Run(t.Context())
			require.ErrorContains(t, err, "cannot open database")
			assert.NotContains(t, err.Error(), "should-stay-private")
		})
	}
}

func TestCommandBoundary(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"hub"}, {"controller"}, {"version", "-extra"}, {"export", "-out", "relative"}, {"migrate", "-config", "missing"}} {
		_, err := gantry.New().WithArgs(args...).Build(t.Context())
		assert.Error(t, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := gantry.New().WithArgs("version").Build(ctx)
	assert.True(t, errors.Is(err, context.Canceled))
}

func TestReleaseCommandsAndManagementScope(t *testing.T) {
	for _, args := range [][]string{{"upgrade"}, {"upgrade", "--list"}, {"self-update", "-v", "0.1.0"}, {"upgrade", "--version", "v0.1.0"}} {
		_, err := gantry.New().WithArgs(args...).Build(t.Context())
		require.NoError(t, err)
	}
	for _, args := range [][]string{{"upgrade", "--version", "1.0"}, {"upgrade", "--version", "v1.2.3-rc.1"}, {"upgrade", "-l", "-v", "v0.1.0"}, {"upgrade", "--version", "../../file"}} {
		_, err := gantry.New().WithArgs(args...).Build(t.Context())
		require.Error(t, err)
	}
	cfg := strings.Replace(sample(t, "hub"), "upgrade, enroll", "upgrade, enroll, upgradeHub", 1)
	require.Contains(t, cfg, "upgradeHub")
	_, err := build(t, "check", cfg)
	require.NoError(t, err)
	for _, invalid := range []string{strings.Replace(cfg, "clusters: ['*']", "clusters: [dev-0]", 1), strings.Replace(cfg, "applications: ['*']", "applications: [gateway]", 1), cfg + "\nupdates: {mode: kubernetes, namespace: fleet}\n", cfg + "\nupdates: {mode: other}\n"} {
		_, err = build(t, "check", invalid)
		assert.Error(t, err)
	}
}
