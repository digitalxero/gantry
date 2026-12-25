// These tests need a simulated database clock and access to the encrypted
// record. Never expose CA key material through the public runtime interface.
package gantry

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testAuthority(t *testing.T, now time.Time) (*hubConfig, authorityRecord) {
	t.Helper()
	cfg := &hubConfig{caKey: make([]byte, 32), ControllerTLS: controllerTLSConfig{Mode: "managed", TrustDomain: "fleet.example.org", ServerName: "controller.example.org", Lifetime: 7 * 24 * time.Hour}}
	rand.Read(cfg.caKey)
	var record authorityRecord
	require.NoError(t, record.rotate(now))
	return cfg, record
}

func TestSealedAuthority(t *testing.T) {
	cfg, record := testAuthority(t, time.Now().UTC())
	one, err := sealAuthority(cfg, 1, &record)
	require.NoError(t, err)
	second, err := sealAuthority(cfg, 1, &record)
	require.NoError(t, err)
	assert.NotEqual(t, one, second)
	result, err := openAuthority(cfg, 1, one)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(result.Current.Key, record.Current.Key))
	assert.True(t, bytes.Equal(result.Next.Key, record.Next.Key))
	raw, err := base64.StdEncoding.DecodeString(one)
	require.NoError(t, err)
	assert.False(t, bytes.Contains(raw, record.Current.Key))
	assert.False(t, bytes.Contains(raw, record.Next.Key))
	raw[len(raw)/2] ^= 1
	for _, sealed := range []string{"malformed", "", base64.StdEncoding.EncodeToString(raw)} {
		_, err = openAuthority(cfg, 1, sealed)
		assert.ErrorIs(t, err, errAuthority)
	}
	_, err = openAuthority(cfg, 2, one)
	assert.ErrorIs(t, err, errAuthority)
	cfg.ControllerTLS.TrustDomain = "other.example.org"
	_, err = openAuthority(cfg, 1, one)
	assert.ErrorIs(t, err, errAuthority)
	cfg.ControllerTLS.TrustDomain = "fleet.example.org"
	rand.Read(cfg.caKey)
	_, err = openAuthority(cfg, 1, one)
	assert.ErrorIs(t, err, errAuthority)
}

func TestAuthorityCutover(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	cfg, record := testAuthority(t, now)
	// Exercise consecutive cutovers, including late promotion after downtime.
	for generation := int64(1); generation <= 3; generation++ {
		when := record.RotateAt
		before, err := record.activate(cfg.ControllerTLS, generation, "", when.Add(-time.Minute))
		require.NoError(t, err)
		_, key, err := newRequest("dev-2")
		require.NoError(t, err)
		raw, err := before.issue(cfg.ControllerTLS, when.Add(-time.Minute), &key.PublicKey, "dev-2", "current")
		require.NoError(t, err)
		block, _ := pem.Decode(raw)
		require.NotNil(t, block)
		leaf, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		assert.Equal(t, "dev-2", cfg.ControllerTLS.clusterID(leaf))
		announced := record.Next.Certificate
		when = when.Add(time.Duration(generation) * time.Hour)
		require.NoError(t, record.rotate(when))
		require.True(t, bytes.Equal(announced, record.Current.Certificate))
		assert.True(t, bytes.Equal(before.parent.Raw, record.Previous))
		after, err := record.activate(cfg.ControllerTLS, generation+1, "", when)
		require.NoError(t, err)
		// An old controller trusts the new hub. A new hub still accepts the
		// old client until it can rotate its key and receive the next bundle.
		_, err = after.server.keyPair.Leaf.Verify(x509.VerifyOptions{CurrentTime: when, DNSName: cfg.ControllerTLS.ServerName, Roots: before.server.peers})
		require.NoError(t, err)
		_, err = leaf.Verify(x509.VerifyOptions{CurrentTime: when, Roots: after.server.peers, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		require.NoError(t, err)
		assert.Len(t, after.server.authorities, 3)
		retired, err := record.activate(cfg.ControllerTLS, generation+1, "", before.parent.NotAfter.Add(time.Second))
		require.NoError(t, err)
		assert.Len(t, retired.server.authorities, 2)
		assert.False(t, bytes.Contains(retired.bundle, certPEM(before.parent.Raw)))
	}
	old := record.Next.Certificate
	offline := record.RotateAt.Add(authorityTerm + 24*time.Hour)
	require.NoError(t, record.rotate(offline))
	assert.Empty(t, record.Previous)
	assert.False(t, bytes.Equal(old, record.Current.Certificate))
	_, err := record.activate(cfg.ControllerTLS, 5, "", offline)
	require.NoError(t, err)
	record.Next.Key = record.Current.Key
	_, err = record.activate(cfg.ControllerTLS, 5, "", offline)
	assert.ErrorIs(t, err, errAuthority)
}

func TestIdentityContinuity(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	cfg, record := testAuthority(t, now.Add(-6*24*time.Hour))
	before, err := record.activate(cfg.ControllerTLS, 1, "", now.Add(-6*24*time.Hour))
	require.NoError(t, err)
	c := &controllerCredentials{cluster: "dev-0", files: cfg.ControllerTLS}
	_, first, err := newRequest(c.cluster)
	require.NoError(t, err)
	raw, err := before.issue(cfg.ControllerTLS, now.Add(-6*24*time.Hour), &first.PublicKey, c.cluster, "active")
	require.NoError(t, err)
	signed := signedCertificate{string(raw), string(before.bundle)}
	doc, previous, err := c.assemble(signed, first, nil)
	require.NoError(t, err)
	assert.True(t, now.After(renewalTime(previous.keyPair.Leaf)))
	_, err = c.identity(doc, previous)
	assert.ErrorIs(t, err, errInvalidIdentity)
	_, next, err := newRequest(c.cluster)
	require.NoError(t, err)
	_, _, err = c.assemble(signed, next, nil)
	assert.ErrorIs(t, err, errInvalidIdentity)
	for _, tc := range []struct {
		name, cluster, enrollment string
		newCA, reuseKey, ok       bool
	}{
		{"normal", "dev-0", "active", false, false, true},
		{"shorter lifetime", "dev-0", "active", false, false, true},
		{"other cluster", "dev-1", "active", false, false, false},
		{"new enrollment", "dev-0", "different", false, false, false},
		{"unannounced root", "dev-0", "active", true, false, false},
		{"repeated key", "dev-0", "active", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := before
			params := cfg.ControllerTLS
			if tc.newCA {
				_, foreign := testAuthority(t, now)
				issuer, err = foreign.activate(params, 2, "", now)
				require.NoError(t, err)
			}
			if tc.name == "shorter lifetime" {
				params.Lifetime = time.Hour
			}
			key := next
			if tc.reuseKey {
				key = first
			}
			leaf, err := issuer.issue(params, now, &key.PublicKey, tc.cluster, tc.enrollment)
			require.NoError(t, err)
			_, _, err = c.assemble(signedCertificate{string(leaf), string(issuer.bundle)}, key, previous)
			if tc.ok {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, errInvalidIdentity)
			}
		})
	}
}

func TestIdentityFileReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	store := newIdentityStore(controllerTLSConfig{IdentityFile: path}, nil)
	ctx := t.Context()
	require.NoError(t, os.WriteFile(path, []byte("first"), 0600))
	old, err := store.read(ctx)
	require.NoError(t, err)
	require.NoError(t, store.replace(ctx, old, []byte("second")))
	assert.ErrorIs(t, store.replace(ctx, old, []byte("stale")), errIdentityChanged)
	data, err := store.read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "second", string(data.data))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	require.NoError(t, os.Chmod(path, 0644))
	_, err = store.read(ctx)
	assert.ErrorIs(t, err, errInvalidIdentity)
	require.NoError(t, os.Chmod(path, 0600))
	link := identityStore{file: path + "-link"}
	require.NoError(t, os.Symlink(path, link.file))
	_, err = link.read(ctx)
	assert.ErrorIs(t, err, errInvalidIdentity)
}
