// Command sandbox runs the actual Gantry binaries against a local, isolated
// Kubernetes API. The three demo destinations use separate namespaces.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type data = map[string]any

type example struct {
	path, tree, edit, values, selector, filters string
	targets                                     []string
}

var examples = map[string]example{
	"local": {
		path: "examples/local", tree: "examples/local", edit: "environments/dev.yaml",
		values:   "environment: dev\nmessage: Parcel delivered\nworkload:\n  pinPort: true\n",
		selector: "selector: {environment: dev}", filters: "environment=dev",
		targets: []string{"dev-0", "dev-1", "dev-2"},
	},
	"shipping": {
		path: "examples/shipping", tree: "examples/shipping/repository", edit: "services/worker/tracking/values_lab.yaml",
		values:   "message: Parcel delivered\npinPort: true\n",
		selector: "selector: {project: lab, cluster_type: worker}", filters: "project=lab cluster_type=worker",
		targets: []string{"dev-0", "dev-1"},
	},
}

func main() {
	name := flag.String("example", "local", "local or shipping")
	flag.Parse()
	ex, ok := examples[*name]
	if !ok {
		fmt.Fprintln(os.Stderr, "choose local or shipping")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := ex.run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (ex example) config(name string) (data, error) {
	b, err := os.ReadFile(filepath.Join(ex.path, name+".yaml"))
	if err != nil {
		return nil, err
	}
	var cfg data
	err = yaml.Unmarshal(b, &cfg)
	return cfg, err
}
func save(path string, v data) error {
	b, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0600)
}

func (ex example) run(ctx context.Context) (result error) {
	root, err := os.MkdirTemp("", "gantry-sandbox-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(root)) }()
	fmt.Println("Starting a local Kubernetes API. Your existing clusters are untouched.")
	local := false
	server := &envtest.Environment{UseExistingCluster: &local}
	kc, err := server.Start()
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, server.Stop()) }()
	kubeconfig := filepath.Join(root, "kubeconfig")
	if err = os.WriteFile(kubeconfig, server.KubeConfig, 0600); err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(kc)
	if err != nil {
		return err
	}

	// Bind only on loopback. The disposable identity files live for this run.
	ids := []string{"dev-0", "dev-1", "dev-2"}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctrl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = socket.Close()
		return err
	}
	ctrlAddr := ctrl.Addr().String()
	_ = ctrl.Close()
	addr := socket.Addr().String()
	_ = socket.Close()
	origin := "http://" + addr
	secret := func() string { return rand.Text() + rand.Text() }
	operator, hook := secret(), secret()
	hub, err := ex.config("hub")
	if err != nil {
		return err
	}
	hub["publicURL"], hub["listen"] = origin, addr
	hub["controllerListen"] = ctrlAddr
	var caKey [32]byte
	rand.Read(caKey[:])
	delete(hub["clusters"].(data), "live-0")
	delete(hub["applications"].(data), "gateway")
	operators := hub["roles"].(data)["operators"].(data)
	operators["actions"] = slices.DeleteFunc(operators["actions"].([]any), func(action any) bool { return action == "upgrade" })
	cfg := filepath.Join(root, "hub.yaml")
	if err = save(cfg, hub); err != nil {
		return err
	}
	env := []string{"GANTRY_CA_KEY=" + hex.EncodeToString(caKey[:]), "GANTRY_DATABASE_URL=" + os.Getenv("GANTRY_LAB_DB"), "GANTRY_OPERATOR=" + operator, "GANTRY_OBSERVER=" + secret(), "GANTRY_PUSH_SECRET=" + hook}
	tokens := map[string]string{}
	for _, id := range ids {
		tokens[id] = secret()
		key := hub["clusters"].(data)[id].(data)["tokenEnv"].(string)
		env = append(env, key+"="+tokens[id])
		if _, err = client.CoreV1().Namespaces().Create(ctx, &core.Namespace{ObjectMeta: meta.ObjectMeta{Name: id}}, meta.CreateOptions{}); err != nil {
			return err
		}
	}
	repo := filepath.Join(root, "tracking")
	original, fixed, err := ex.repository(ctx, repo)
	if err != nil {
		return err
	}
	candidate, err := filepath.Abs("dist/candidate")
	if err != nil {
		return err
	}
	binary, err := os.Open(candidate)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(hash, binary)
	err = errors.Join(err, binary.Close())
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	var processes []*exec.Cmd
	defer func() {
		cancel()
		for _, cmd := range processes {
			_ = cmd.Wait()
		}
	}()
	start := func(mode, path string, env ...string) error {
		cmd := exec.CommandContext(ctx, "dist/gantry", mode, "-config", path)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}, env...)
		cmd.Stderr = os.Stderr
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 8 * time.Second
		if err := cmd.Start(); err != nil {
			return err
		}
		processes = append(processes, cmd)
		return nil
	}
	if err = start("hub", cfg, env...); err != nil {
		return err
	}
	if err = wait(ctx, origin+"/readyz", "", func([]byte) bool { return true }); err != nil {
		return err
	}
	for _, id := range ids {
		controller, err := ex.config("controller")
		if err != nil {
			return err
		}
		controller["hubURL"], controller["cluster"], controller["kubeconfig"], controller["listen"] = "https://"+ctrlAddr, id, kubeconfig, "127.0.0.1:0"
		identity := filepath.Join(root, id+"-identity.json")
		enroll := exec.CommandContext(ctx, "dist/gantry", "enroll", "-cluster", id, "-out", identity, "-trust-domain", controller["controllerTLS"].(data)["trustDomain"].(string), "-hub", origin)
		enroll.Env = []string{"GANTRY_OPERATOR=" + operator}
		enroll.Stderr = os.Stderr
		if err = enroll.Run(); err != nil {
			return err
		}
		controller["controllerTLS"].(data)["identityFile"] = identity
		app := controller["applications"].(data)["tracking"].(data)
		app["namespace"], app["url"] = id, repo
		controller["upgrade"] = data{"previewOnly": true, "namespace": "control", "deployment": "gantry", "container": "controller", "candidates": data{
			"0.3.0": data{"binary": candidate, "sha256": hex.EncodeToString(hash.Sum(nil)), "image": "registry.example.org/gantry@sha256:" + strings.Repeat("2", 64)},
		}}
		file := filepath.Join(root, id+".yaml")
		if err = save(file, controller); err != nil {
			return err
		}
		if err = start("controller", file, "GANTRY_DEV_0="+tokens[id]); err != nil {
			return err
		}
	}
	payload, _ := json.Marshal(data{"repository": data{"full_name": "shipping/parcel-tracker"}, "ref": "refs/heads/main", "before": strings.Repeat("0", 40), "after": original})
	mac := hmac.New(sha256.New, []byte(hook))
	mac.Write(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", origin+"/api/v1/hooks/github/tracking", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	if err = resp.Body.Close(); err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return errors.New("sandbox push rejected")
	}
	err = wait(ctx, origin+"/api/v1/fleet", operator, func(b []byte) bool {
		var state struct{ Jobs []struct{ Status string } }
		if json.Unmarshal(b, &state) != nil || len(state.Jobs) != len(ex.targets) {
			return false
		}
		for _, job := range state.Jobs {
			if job.Status != "succeeded" {
				return false
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if os.Getenv("GANTRY_LAB_SMOKE") == "1" {
		return ex.verify(ctx, client, origin, operator, fixed)
	}
	fmt.Printf("\nOpen %s\nOperator token   %s\n\nPreview 0.3.0 on dev-0. Then deploy tracking to %s with this commit.\n%s\n\nThe sandbox permits previews only. Ctrl-C removes this local fleet.\n", origin, operator, ex.filters, fixed)
	<-ctx.Done()
	return nil
}

func wait(ctx context.Context, url, token string, ready func([]byte) bool) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			body, err := io.ReadAll(resp.Body)
			err = errors.Join(err, resp.Body.Close())
			if err == nil && resp.StatusCode == 200 && ready(body) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return ctx.Err()
}

func (ex example) repository(ctx context.Context, repo string) (string, string, error) {
	if err := os.CopyFS(repo, os.DirFS(ex.tree)); err != nil {
		return "", "", err
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"HOME=" + repo, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := git("init", "--initial-branch=main"); err != nil {
		return "", "", err
	}
	commit := func(message string) (string, error) {
		if _, err := git("add", "--all"); err != nil {
			return "", err
		}
		if _, err := git("-c", "user.name=Shipping", "-c", "user.email=shipping@example.org", "commit", "-m", message); err != nil {
			return "", err
		}
		return git("rev-parse", "HEAD")
	}
	first, err := commit("Enable parcel tracking")
	if err != nil {
		return "", "", err
	}
	if err = os.WriteFile(filepath.Join(repo, ex.edit), []byte(ex.values), 0600); err != nil {
		return "", "", err
	}
	second, err := commit("Pin the server port")
	return first, second, err
}
