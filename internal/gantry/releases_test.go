package gantry

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type releaseTransport map[string]string

func (m releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	data, found := m[strings.TrimPrefix(req.URL.String(), releaseAPI)]
	status := 200
	if !found {
		status = 404
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data)), Request: req, Header: http.Header{}}, nil
}

func releaseFixture(t *testing.T) (releaseClient, releaseTransport, signedRelease) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	encode := func(x any) string { b, err := json.Marshal(x); require.NoError(t, err); return string(b) }
	const content = "test executable bytes"
	name := binaryName()
	rel := signedRelease{Version: "1.10.1", Commit: strings.Repeat("e", 40), Image: releaseImage + strings.Repeat("c", 64), Binaries: map[string]string{name: digest([]byte(content))}}
	payload := []byte(encode(rel))
	sum := sha256.Sum256(payload)
	signature, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	require.NoError(t, err)
	entry := func(v string, valid bool) any {
		var links []map[string]string
		for _, f := range []string{"releases.json", name, name + ".sha256"} {
			host := releaseAPI
			if !valid {
				host = "https://example.org"
			}
			links = append(links, map[string]string{"url": host + packagePath(v) + f})
		}
		return map[string]any{"tag_name": "v" + v, "assets": map[string]any{"links": links}, "commit": map[string]string{"id": rel.Commit}}
	}
	root := packagePath(rel.Version)
	responses := releaseTransport{
		"/releases?per_page=100":    encode([]any{entry("1.9.0", true), entry("2.0.0", false), entry("3.0.0-rc.1", true), entry(rel.Version, true)}),
		"/releases/v" + rel.Version: encode(entry(rel.Version, true)),
		root + "releases.json":      encode(map[string][]byte{"manifest": payload, "signature": signature}),
		root + name + ".sha256":     rel.Binaries[name] + "  " + name + "\n",
		root + name:                 content,
	}
	return releaseClient{http: &http.Client{Transport: responses}, key: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})}, responses, rel
}

func TestReleaseDiscoveryAndAtomicReplacement(t *testing.T) {
	c, files, rel := releaseFixture(t)
	for _, requested := range []string{"", rel.Version} {
		actual, err := c.resolve(t.Context(), requested)
		require.NoError(t, err)
		assert.Equal(t, &rel, actual)
	}
	original := filepath.Join(t.TempDir(), "gantry")
	require.NoError(t, os.WriteFile(original, []byte("old"), 0750))
	require.NoError(t, os.Chmod(original, 0750))
	path, err := c.replace(t.Context(), &rel, original)
	require.NoError(t, err)
	assert.Equal(t, original, path)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, files[packagePath(rel.Version)+binaryName()], string(b))
	st, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0750), st.Mode().Perm())
}

func TestReleaseRejectsTamperingAndCleansTemporaryFiles(t *testing.T) {
	for _, test := range []string{"wrong signature", "commit disagrees", "bad checksum", "wrong asset name", "changed binary", "canceled", "missing asset"} {
		t.Run(test, func(t *testing.T) {
			c, files, rel := releaseFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			original := filepath.Join(t.TempDir(), "gantry")
			require.NoError(t, os.WriteFile(original, []byte("old"), 0755))
			binary := packagePath(rel.Version) + binaryName()
			switch test {
			case "wrong signature":
				c.key = releasePublicKey
			case "commit disagrees":
				path := "/releases/v" + rel.Version
				files[path] = strings.ReplaceAll(files[path], rel.Commit, strings.Repeat("f", 40))
			case "bad checksum":
				files[binary+".sha256"] = strings.Repeat("0", 64) + "  " + binaryName()
			case "wrong asset name":
				files[binary+".sha256"] = rel.Binaries[binaryName()] + "  other"
			case "changed binary":
				files[binary] = "bad"
			case "missing asset":
				delete(files, binary)
			case "canceled":
				cancel()
			}
			target, err := c.resolve(ctx, rel.Version)
			if err == nil {
				_, err = c.replace(ctx, target, original)
			}
			require.Error(t, err)
			data, err := os.ReadFile(original)
			require.NoError(t, err)
			assert.Equal(t, "old", string(data))
			entries, err := os.ReadDir(filepath.Dir(original))
			require.NoError(t, err)
			assert.Len(t, entries, 1)
		})
	}
}

func TestControllerAuthenticatesReviewedRelease(t *testing.T) {
	c, files, rel := releaseFixture(t)
	req := &rehearsal{Target: rel.Version, Image: rel.Image, BinaryHash: rel.Binaries[binaryName()]}
	candidate, err := c.stage(t.Context(), req)
	require.NoError(t, err)
	defer removeTemporaryFile(candidate.Binary)
	require.FileExists(t, candidate.Binary)
	req.Image = releaseImage + strings.Repeat("d", 64)
	_, err = c.stage(t.Context(), req)
	require.Error(t, err)
	req.Image = rel.Image
	req.BinaryHash = strings.Repeat("1", 64)
	_, err = c.stage(t.Context(), req)
	require.Error(t, err)
	s := updateService{client: c}
	s.refresh(t.Context(), true)
	require.Equal(t, &rel, s.latest())
	delete(files, "/releases?per_page=100")
	s.refresh(t.Context(), true)
	require.Equal(t, &rel, s.latest(), "repeated requests within the throttle window use the cache")
	stale := time.Now().Add(-3 * time.Hour)
	s.check.Store(&releaseCheck{release: &rel, at: stale, verified: stale})
	assert.Nil(t, s.latest())
	s.refresh(t.Context(), true)
	assert.Nil(t, s.latest(), "a failed verification must not offer an upgrade")
}

type releaseOutage struct {
	http.RoundTripper
	status int
}

func (o releaseOutage) RoundTrip(req *http.Request) (*http.Response, error) {
	if o.status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: o.status, Body: http.NoBody, Request: req, Header: http.Header{}}, nil
}

// Controllers drop their candidate as soon as the hub stops offering it,
// which invalidates a preview an operator is still reviewing.
func TestRegistryOutageKeepsTheVerifiedRelease(t *testing.T) {
	c, files, rel := releaseFixture(t)
	for name, status := range map[string]int{"connection lost": 0, "server error": 503, "throttled": 429} {
		t.Run(name, func(t *testing.T) {
			s := updateService{client: c}
			checked := time.Now().Add(-90 * time.Minute)
			s.check.Store(&releaseCheck{release: &rel, at: checked, verified: checked})
			s.client.http = &http.Client{Transport: releaseOutage{status: status}}
			s.refresh(t.Context(), false)
			require.Equal(t, &rel, s.latest(), "no answer from the registry is not a retraction")
			retry := s.check.Load()
			assert.True(t, retry.at.After(checked), "the failed attempt is still recorded")
			assert.Equal(t, checked, retry.verified, "an outage never extends how long a release is trusted")
			s.refresh(t.Context(), false)
			assert.Same(t, retry, s.check.Load(), "the next attempt waits for the retry interval")
			s.check.Store(&releaseCheck{release: &rel, at: time.Now().Add(-11 * time.Minute), verified: time.Now().Add(-121 * time.Minute)})
			s.refresh(t.Context(), false)
			assert.Nil(t, s.latest(), "a release that cannot be rechecked still expires")
		})
	}
	s := updateService{client: c}
	checked := time.Now().Add(-90 * time.Minute)
	s.check.Store(&releaseCheck{release: &rel, at: checked, verified: checked})
	files[packagePath(rel.Version)+"releases.json"] = `{"manifest":"e30=","signature":"AA=="}`
	s.refresh(t.Context(), false)
	assert.Nil(t, s.latest(), "a registry that answers with an unverifiable release withdraws it")
}

func TestReleaseBoundaries(t *testing.T) {
	assert.True(t, newer("1.10.0", "1.9.9"))
	assert.True(t, newer("0.1.0", "0.1.0-dev"))
	for _, v := range []string{"0.1.0", "0.0.1", "1.3.1-rc.1", "bad", "1.2.3+other", "1.2.3/extra"} {
		assert.False(t, newer(v, "0.1.0"), v)
	}
	for _, addr := range []string{"http://gitlab.com", "https://invalid.example", "https://gitlab.com@evil.example/", "https://storage.googleapis.com.evil.example"} {
		u, err := url.Parse(addr)
		require.NoError(t, err)
		require.Error(t, releaseRedirect(&http.Request{URL: u, Header: http.Header{}}, nil))
	}
	u, err := url.Parse("https://storage.googleapis.com/example")
	require.NoError(t, err)
	r := &http.Request{URL: u, Header: http.Header{}}
	r.Header.Set("PRIVATE-TOKEN", "temporary")
	require.NoError(t, releaseRedirect(r, nil))
	assert.Empty(t, r.Header.Get("PRIVATE-TOKEN"))
}

func TestControllerUpdateKeepsPinsOutOfNotifications(t *testing.T) {
	pins := map[string]*candidate{"1.9.0": {}, "1.10.0": {}, "1.11.0-rc.1": {}}
	assert.Equal(t, "1.10.0", controllerUpdate("1.9.0", pins))
	assert.Equal(t, "1.10.0", controllerUpdate("1.10.0-rc.2", pins))
	assert.Empty(t, controllerUpdate("1.10.0", pins))
	assert.Empty(t, controllerUpdate("1.12.0", pins))
	assert.Empty(t, controllerUpdate("1.0.0", nil))
	assert.True(t, controllerPlatform("gantry-linux-amd64"))
	assert.True(t, controllerPlatform("gantry-linux-arm64"))
	assert.False(t, controllerPlatform("gantry-darwin-arm64"))
}
