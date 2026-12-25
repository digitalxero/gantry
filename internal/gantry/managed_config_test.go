package gantry_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"gantry/internal/gantry"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func managedConfig(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../examples/local", name+".yaml"))
	require.NoError(t, err)
	return string(raw)
}

func TestIdentityConfiguration(t *testing.T) {
	hub, controller := managedConfig(t, "hub"), managedConfig(t, "controller")
	const identity = "identityFile: /var/lib/gantry/identity.json"
	const server = "serverName: 127.0.0.1"
	for _, cfg := range []string{hub, controller, strings.Replace(hub, "  mode: managed\n", "", 1),
		strings.Replace(controller, "  mode: managed\n", "", 1), strings.Replace(controller, identity, "secretName: dev-0.id\n  secretNamespace: gantry-system", 1),
		strings.Replace(hub, server, "serverName: hub.example.org\n  lifetime: 168h", 1), strings.Replace(hub, server, "serverName: '::1'\n  lifetime: 90s", 1),
		strings.Replace(sample(t, "hub"), "  mode: external\n", "", 1), strings.Replace(sample(t, "controller"), "  mode: external\n", "", 1)} {
		_, err := build(t, "check", cfg)
		require.NoError(t, err)
	}
	for _, tc := range []struct{ name, cfg, old, next string }{
		{"empty host", hub, server, ""},
		{"host with port", hub, server, "serverName: hub.example.org:8443"},
		{"wildcard host", hub, server, "serverName: '*.example.org'"},
		{"too long", hub, server, server + "\n  lifetime: 169h"},
		{"too short", hub, server, server + "\n  lifetime: 89s"},
		{"wrong role", hub, server, server + "\n  " + identity},
		{"unsafe key", hub, server, server + "\n  keyEnv: GANTRY_DEV_0"},
		{"app scoped enrollment", hub, "applications: ['*']", "applications: [tracking]"},
		{"mixed mode", hub, server, server + "\n  keyFile: /tmp/key"},
		{"wrong mode", controller, "mode: managed", "mode: off"},
		{"missing storage", controller, identity, ""},
		{"multiple stores", controller, identity, identity + "\n  secretName: tls\n  secretNamespace: control"},
		{"relative file", controller, identity, "identityFile: ./identity.json"},
		{"missing namespace", controller, identity, "secretName: dev-0"},
		{"unsafe secret", controller, identity, "secretNamespace: gantry\n  secretName: ../dev-0"},
		{"hub option", controller, identity, identity + "\n  keyEnv: GANTRY_CA_KEY"},
		{"external key", controller, identity, identity + "\n  caFile: /tmp/roots"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, tc.cfg, tc.old)
			cmd, err := build(t, "check", strings.Replace(tc.cfg, tc.old, tc.next, 1))
			require.Error(t, err)
			assert.Nil(t, cmd)
		})
	}
}

func TestHubNeedsDistinctCAKey(t *testing.T) {
	config := managedConfig(t, "hub")
	for _, key := range []string{"GANTRY_OPERATOR", "GANTRY_OBSERVER", "GANTRY_PUSH_SECRET", "GANTRY_DEV_0", "GANTRY_DEV_1", "GANTRY_DEV_2", "GANTRY_LIVE_0"} {
		t.Setenv(key, key+strings.Repeat("x", 32))
	}
	t.Setenv("GANTRY_DATABASE_URL", "postgres://localhost/unused")
	t.Setenv("GANTRY_DEV_1", strings.Repeat("cd", 32))
	for _, bad := range []string{"", strings.Repeat("f", 63), strings.Repeat("q", 64), os.Getenv("GANTRY_DEV_1")} {
		t.Setenv("GANTRY_CA_KEY", bad)
		_, err := build(t, "hub", config)
		require.Error(t, err)
		if bad != "" {
			assert.NotContains(t, err.Error(), bad)
		}
	}
	t.Setenv("GANTRY_CA_KEY", strings.Repeat("ab", 32))
	_, err := build(t, "hub", config)
	require.NoError(t, err)
}

func TestEnrollmentBoundary(t *testing.T) {
	out := filepath.Join(t.TempDir(), "id")
	for _, args := range [][]string{
		{}, {"-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", "relative"},
		{"-cluster", "dev-0", "-trust-domain", "bad/path", "-out", out},
		{"-cluster", "../dev-0", "-trust-domain", "fleet.example.org", "-out", out},
		{"-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", out, "-hub", "http://fleet.example.org"},
		{"-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", out, "-hub", "https://token@fleet.example.org"},
		{"-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", out, "-hub", "https://fleet.example.org/api"},
		{"-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", out, "-insecure"},
	} {
		_, err := gantry.New().WithArgs(append([]string{"enroll"}, args...)...).Build(t.Context())
		require.Error(t, err)
	}
	var followed, called atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			followed.Store(true)
			return
		}
		called.Store(true)
		http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	t.Setenv("GANTRY_OPERATOR", strings.Repeat("X", 48))
	cmd, err := gantry.New().WithArgs("enroll", "-cluster", "dev-0", "-trust-domain", "fleet.example.org", "-out", out, "-hub", s.URL).Build(t.Context())
	require.NoError(t, err)
	err = cmd.Run(t.Context())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), os.Getenv("GANTRY_OPERATOR"))
	assert.True(t, called.Load())
	assert.False(t, followed.Load())
	assert.NoFileExists(t, out)
	called.Store(false)
	require.NoError(t, os.WriteFile(out, []byte("preserve"), 0600))
	require.Error(t, cmd.Run(t.Context()))
	assert.False(t, called.Load())
	content, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "preserve", string(content))
}
