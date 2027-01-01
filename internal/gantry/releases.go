package gantry

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

const (
	releaseAPI   = "https://gitlab.com/api/v4/projects/90742582"
	releaseImage = "registry.gitlab.com/digitalxero/gantry@sha256:"
	binaryLimit  = 256 << 20
)

// The same key signs the OCI digest and the mapping from version to binaries.
// Never take a verification key or a download origin from a release link.
//
//go:embed keys/cosign.pub
var releasePublicKey []byte

type releaseClient struct {
	http  *http.Client
	key   []byte
	token string
}

func gitlabReleases() releaseClient {
	return releaseClient{http: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: releaseRedirect}, key: releasePublicKey}
}

func releaseRedirect(req *http.Request, via []*http.Request) error {
	req.Header.Del("PRIVATE-TOKEN")
	host := req.URL.Host
	if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil ||
		(host != "gitlab.com" && host != "storage.googleapis.com" && !strings.HasSuffix(host, ".storage.googleapis.com")) {
		return errors.New("unexpected GitLab download redirect")
	}
	return nil
}

// The registry did not answer: a network failure, a timeout, a throttle or
// a server error. An answer that fails verification is a different case.
var errRegistryUnreachable = errors.New("cannot reach the Gantry release registry")

func (c releaseClient) get(ctx context.Context, path string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseAPI+path, nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Redirect targets may contain short-lived object store credentials.
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return errRegistryUnreachable
	}
	defer closeResource(resp.Body)
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%w: GitLab returned HTTP %d for %s", errRegistryUnreachable, resp.StatusCode, path)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitLab returned HTTP %d for %s", resp.StatusCode, path)
	}
	if resp.ContentLength > limit {
		return errors.New("release asset exceeds the size limit")
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("%w: read release asset: %w", errRegistryUnreachable, err)
	}
	if n > limit || n == 0 {
		return errors.New("invalid release asset size")
	}
	return nil
}

type gitlabRelease struct {
	Tag      string `json:"tag_name"`
	Date     string `json:"released_at"`
	Upcoming bool   `json:"upcoming_release"`
	Commit   struct {
		ID string `json:"id"`
	} `json:"commit"`
	Assets struct {
		Links []struct {
			URL string `json:"url"`
		} `json:"links"`
	} `json:"assets"`
}

type signedRelease struct {
	Version  string            `json:"version"`
	Commit   string            `json:"commit"`
	Image    string            `json:"image"`
	Binaries map[string]string `json:"binaries"`
}

func stableVersion(v string) bool {
	parsed, err := semver.StrictNewVersion(v)
	return err == nil && parsed.Prerelease() == "" && parsed.Metadata() == "" && len(v) <= 64
}

func newer(target, current string) bool {
	from, err := semver.StrictNewVersion(current)
	if err != nil || !stableVersion(target) {
		return false
	}
	to, err := semver.StrictNewVersion(target)
	return err == nil && to.GreaterThan(from)
}

// Keep rollback and prerelease pins available for a deliberate preview, but
// only advertise a newer stable version as an update.
func controllerUpdate(current string, candidates map[string]*candidate) string {
	best := current
	for v := range candidates {
		if newer(v, best) {
			best = v
		}
	}
	if best == current {
		return ""
	}
	return best
}

func controllerPlatform(name string) bool {
	return name == "gantry-linux-amd64" || name == "gantry-linux-arm64"
}

func binaryName() string {
	name := "gantry-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func packagePath(v string) string { return "/packages/generic/gantry/v" + v + "/" }

func (r gitlabRelease) has(name string) bool {
	if !strings.HasPrefix(r.Tag, "v") || !stableVersion(r.Tag[1:]) {
		return false
	}
	want := releaseAPI + packagePath(r.Tag[1:]) + name
	for _, link := range r.Assets.Links {
		if link.URL == want {
			return true
		}
	}
	return false
}

func (r gitlabRelease) supports(name string) bool {
	return r.has("releases.json") && r.has(name) && r.has(name+".sha256")
}

// A release can be backfilled out of order. Use semantic versions, never
// timestamps or the ordering of links returned by the registry.
func (c releaseClient) list(ctx context.Context) ([]gitlabRelease, error) {
	var data strings.Builder
	if err := c.get(ctx, "/releases?per_page=100", &data, 8<<20); err != nil {
		return nil, err
	}
	var releases []gitlabRelease
	if err := json.Unmarshal([]byte(data.String()), &releases); err != nil {
		return nil, errors.New("invalid GitLab releases response")
	}
	releases = slices.DeleteFunc(releases, func(r gitlabRelease) bool {
		return r.Upcoming || !strings.HasPrefix(r.Tag, "v") || !stableVersion(r.Tag[1:])
	})
	slices.SortFunc(releases, func(a, b gitlabRelease) int {
		av, _ := semver.StrictNewVersion(a.Tag[1:])
		bv, _ := semver.StrictNewVersion(b.Tag[1:])
		return bv.Compare(av)
	})
	return releases, nil
}

func (c releaseClient) resolve(ctx context.Context, requested string) (*signedRelease, error) {
	name := binaryName()
	if requested == "" {
		all, err := c.list(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range all {
			if r.supports(name) {
				return c.verify(ctx, r)
			}
		}
		return nil, fmt.Errorf("no stable GitLab release for %s", name)
	}
	if !stableVersion(requested) {
		return nil, errors.New("expected a stable version such as v0.1.0")
	}
	var data strings.Builder
	if err := c.get(ctx, "/releases/v"+requested, &data, 512<<10); err != nil {
		return nil, err
	}
	var r gitlabRelease
	if json.Unmarshal([]byte(data.String()), &r) != nil || r.Tag != "v"+requested || r.Upcoming || !r.supports(name) {
		return nil, fmt.Errorf("release v%s is unavailable for %s", requested, name)
	}
	return c.verify(ctx, r)
}

func (c releaseClient) verify(ctx context.Context, r gitlabRelease) (*signedRelease, error) {
	v := r.Tag[1:]
	var data strings.Builder
	if err := c.get(ctx, packagePath(v)+"releases.json", &data, 64<<10); err != nil {
		return nil, err
	}
	var envelope struct{ Manifest, Signature []byte }
	if json.Unmarshal([]byte(data.String()), &envelope) != nil {
		return nil, errors.New("invalid release catalog")
	}
	block, _ := pem.Decode(c.key)
	if block == nil {
		return nil, errors.New("missing Gantry release key")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	pub, ok := key.(*ecdsa.PublicKey)
	sum := sha256.Sum256(envelope.Manifest)
	if err != nil || !ok || !ecdsa.VerifyASN1(pub, sum[:], envelope.Signature) {
		return nil, errors.New("invalid Gantry release signature")
	}
	var rel signedRelease
	if json.Unmarshal(envelope.Manifest, &rel) != nil || rel.Version != v || rel.Commit != r.Commit.ID ||
		len(rel.Commit) != 40 || !strings.HasPrefix(rel.Image, releaseImage) || !checksum.MatchString(strings.TrimPrefix(rel.Image, releaseImage)) ||
		!checksum.MatchString(rel.Binaries[binaryName()]) {
		return nil, errors.New("signed release does not match the requested commit, image or platform")
	}
	for name, sum := range rel.Binaries {
		if !checksum.MatchString(sum) || !r.supports(name) {
			return nil, errors.New("incomplete release assets")
		}
	}
	return &rel, nil
}

// Download on the destination filesystem. Never make bytes executable until
// the signed digest, GitLab checksum sidecar and downloaded content agree.
func (c releaseClient) download(ctx context.Context, r *signedRelease, dir string, mode os.FileMode) (string, error) {
	name := binaryName()
	path := packagePath(r.Version) + name
	var sidecar strings.Builder
	if err := c.get(ctx, path+".sha256", &sidecar, 512); err != nil {
		return "", err
	}
	fields := strings.Fields(sidecar.String())
	if len(fields) != 2 || fields[0] != r.Binaries[name] || fields[1] != name || !checksum.MatchString(fields[0]) {
		return "", errors.New("checksum file does not match the signed release")
	}
	f, err := os.CreateTemp(dir, ".gantry-update-*")
	if err != nil {
		return "", fmt.Errorf("create update file next to the executable: %w", err)
	}
	sum := sha256.New()
	err = c.get(ctx, path, io.MultiWriter(f, sum), binaryLimit)
	if err == nil && hex.EncodeToString(sum.Sum(nil)) != fields[0] {
		err = errors.New("downloaded Gantry executable failed SHA-256 verification")
	}
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		removeTemporaryFile(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (c releaseClient) replace(ctx context.Context, r *signedRelease, path string) (string, error) {
	original, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !original.Mode().IsRegular() {
		return "", errors.New("expected a regular Gantry executable")
	}
	tmp, err := c.download(ctx, r, filepath.Dir(path), original.Mode())
	if err != nil {
		return "", err
	}
	defer removeTemporaryFile(tmp)
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(original, current) {
		return "", errors.New("executable changed during download")
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	// Rename over the intact original in one operation. A Windows process
	// may hold the destination open, so leave a verified .new file then.
	if err = os.Rename(tmp, path); err != nil && runtime.GOOS == "windows" {
		path += ".new"
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return "", fmt.Errorf("install update: %w", err)
	}
	return path, nil
}

// stage downloads only when an operator requests a preview or approves one.
// The existing renderer re-hashes the open descriptor before every execution.
func (c releaseClient) stage(ctx context.Context, req *rehearsal) (*candidate, error) {
	r, err := c.resolve(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	if r.Image != req.Image || r.Binaries[binaryName()] != req.BinaryHash {
		return nil, errors.New("reviewed candidate differs from the signed release")
	}
	path, err := c.download(ctx, r, os.TempDir(), 0500)
	if err != nil {
		return nil, err
	}
	return &candidate{Image: r.Image, SHA256: req.BinaryHash, Binary: path, GitLab: true}, nil
}
