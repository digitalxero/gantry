package gantry

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Inputs are materialized once and reused for both renderers. Only paths in
// the selected Git tree can be read. No checkout, submodule or shell hook runs.
type renderInput struct {
	requireScaling bool
	Root           string   `json:"root"`
	Application    string   `json:"application"`
	Namespace      string   `json:"namespace"`
	Chart          string   `json:"chart"`
	Values         []string `json:"values"`
	Cluster        string   `json:"cluster"`
	KubeVersion    string   `json:"kubeVersion"`
}

var labelSlot = regexp.MustCompile(`\{([^{}]+)\}`)

func resolvePaths(templates []string, labels map[string]string) ([]string, error) {
	paths := make([]string, 0, len(templates))
	for _, pattern := range templates {
		missing := false
		path := labelSlot.ReplaceAllStringFunc(pattern, func(token string) string {
			value := labels[token[1:len(token)-1]]
			if value == "" || strings.ContainsAny(value, "/\\") {
				missing = true
			}
			return value
		})
		if missing || !fs.ValidPath(path) || strings.ContainsAny(path, "{}\\") || path == "." {
			return nil, errors.New("invalid or missing label in values path")
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-c", "http.followRedirects=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file:https", "LC_ALL=C"}
	cmd.Dir = dir
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

func source(ctx context.Context, base string, cfg *controllerConfig, app installation, kubeVersion, previous string) (renderInput, string, error) {
	var input renderInput
	b := cfg.Applications[app.Application]
	if b == nil || b.Repository != app.Repository || b.Ref != app.Ref || !revisionOK(app.Revision) || app.Labels["cluster"] != cfg.Cluster {
		return input, "", errors.New("application is outside the local binding")
	}
	values, err := resolvePaths(b.ValueFiles, app.Labels)
	if err != nil {
		return input, "", err
	}
	work := filepath.Join(base, "repo")
	if err = os.Mkdir(work, 0700); err != nil {
		return input, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err = git(ctx, work, "init", "--quiet", "--bare").Run(); err != nil {
		return input, "", errors.New("git init failed")
	}
	fetch := git(ctx, work, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--", b.URL, b.Ref)
	if ca := os.Getenv("SSL_CERT_FILE"); ca != "" {
		if !filepath.IsAbs(ca) {
			return input, "", errors.New("trusted CA bundle needs an absolute path")
		}
		fetch.Env = append(fetch.Env, "GIT_SSL_CAINFO="+ca)
	}
	if b.gitToken != "" {
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + b.gitToken))
		fetch.Env = append(fetch.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth)
	}
	if err = fetch.Run(); err != nil {
		return input, "", errors.New("git fetch failed")
	}
	if err = git(ctx, work, "merge-base", "--is-ancestor", app.Revision, "FETCH_HEAD").Run(); err != nil {
		return input, "", errors.New("revision outside allowed branch")
	}
	if previous != "" && (!revisionOK(previous) || git(ctx, work, "merge-base", "--is-ancestor", previous, app.Revision).Run() != nil) {
		return input, "", errors.New("push would replace a newer or unrelated revision")
	}
	input = renderInput{requireScaling: b.ScaleTarget != "", Application: app.Application, Cluster: cfg.Cluster, Namespace: b.Namespace, Chart: b.Chart, Values: values, KubeVersion: kubeVersion}
	hasher := sha256.New()
	if err = json.NewEncoder(hasher).Encode(input); err != nil {
		return input, "", err
	}
	input.Root = filepath.Join(base, "tree")
	if err = os.Mkdir(input.Root, 0700); err != nil {
		return input, "", err
	}
	args := []string{"archive", "--format=tar", app.Revision, "--", b.Chart}
	for _, name := range values {
		if b.Chart != "." && !strings.HasPrefix(name, b.Chart+"/") && !slices.Contains(args[4:], name) {
			args = append(args, name)
		}
	}
	cmd := git(ctx, work, args...)
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return input, "", err
	}
	if err = cmd.Start(); err != nil {
		return input, "", err
	}
	err = extract(stream, input.Root, hasher)
	if err != nil {
		_ = cmd.Process.Kill()
	} else {
		_, err = io.Copy(io.Discard, stream)
	}
	waitErr := cmd.Wait()
	if err != nil || waitErr != nil {
		return input, "", errors.New("invalid chart or values archive")
	}
	return input, hex.EncodeToString(hasher.Sum(nil)), nil
}

func extract(src io.Reader, dest string, hash io.Writer) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer closeResource(root)
	r := tar.NewReader(src)
	var total int64
	for i := 0; i < 4096; i++ {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !fs.ValidPath(name) || strings.Contains(name, "\\") {
			return errors.New("unsafe filename")
		}
		// Git emits a PAX global header carrying the commit ID.
		if h.Typeflag == tar.TypeDir || h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		total += h.Size
		if h.Typeflag != tar.TypeReg || h.Size > 8<<20 || total > 32<<20 {
			return errors.New("expected bounded regular files")
		}
		if err = root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return err
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%d:%s:%d:", len(name), name, h.Size)
		_, err = io.CopyN(io.MultiWriter(f, hash), r, h.Size)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return errors.New("too many files")
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 32<<20 {
		return 0, errors.New("renderer output exceeds 32 MiB")
	}
	return b.Buffer.Write(p)
}
