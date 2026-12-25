//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gantry/internal/testpki"

	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

type yard struct {
	*harness
	kube                                     kubernetes.Interface
	source, config, oldImage, newImage, hash string
}

func (h *harness) newYard() *yard {
	t := h.t
	log.SetLogger(testr.New(t))
	local := false
	server := &envtest.Environment{UseExistingCluster: &local}
	kc, err := server.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, server.Stop()) })
	require.NotEmpty(t, server.KubeConfig)
	client, err := kubernetes.NewForConfig(kc)
	require.NoError(t, err)
	ctx := t.Context()
	for _, ns := range []string{"dev-0", "dev-1", "dev-2", "control", "shipping", "gantry-system"} {
		_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	y := &yard{harness: h, kube: client, source: filepath.Join(h.dir, "repository"),
		oldImage: "registry.example.org/gantry@sha256:" + strings.Repeat("1", 64),
		newImage: "registry.example.org/gantry@sha256:" + strings.Repeat("2", 64)}
	y.config = write(t, filepath.Join(h.dir, "kubeconfig"), string(server.KubeConfig))
	if strings.HasPrefix(os.Getenv("GANTRY_TEST_DB"), "postgres:") {
		for _, mode := range []string{"hub", "controller", "hub-external-secret", "controller-external-secret", "hub-azure-key-vault", "controller-azure-key-vault"} {
			cmd := exec.Command(filepath.Join(os.Getenv("KUBEBUILDER_ASSETS"), "kubectl"), "--kubeconfig", y.config, "apply", "--server-side", "--dry-run=server", "-f", "../dist/charts/"+mode+".yaml")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			t.Logf("%s Helm resources accepted by the API server", mode)
		}
	}
	candidate, err := os.Open(os.Getenv("GANTRY_TEST_CANDIDATE"))
	require.NoError(t, err)
	defer func() { assert.NoError(t, candidate.Close()) }()
	hash := sha256.New()
	_, err = io.Copy(hash, candidate)
	require.NoError(t, err)
	y.hash = hex.EncodeToString(hash.Sum(nil))
	require.NoError(t, os.CopyFS(y.source, os.DirFS("../examples/local")))
	write(t, filepath.Join(y.source, "workload.yaml"), "workload:\n  enabled: true\n")
	write(t, filepath.Join(y.source, "gateway.yaml"), "workload:\n  pinPort: true\n")
	y.git("init", "--quiet", "--initial-branch=main")
	n := int32(2)
	labels := map[string]string{"gantry.dev/cluster": "dev-0", "app.kubernetes.io/component": "controller"}
	d, err := client.AppsV1().Deployments("control").Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "gantry", Labels: labels},
		Spec: appsv1.DeploymentSpec{Replicas: &n, Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "controller", Image: y.oldImage}},
			}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	y.setReady(ctx, d)
	return y
}

func (y *yard) git(args ...string) string {
	y.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = y.source
	cmd.Env = []string{"HOME=" + y.dir, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.CombinedOutput()
	require.NoError(y.t, err, string(out))
	return strings.TrimSpace(string(out))
}
func (y *yard) commit(title string) string {
	y.git("add", "--all")
	y.git("-c", "user.name=Shipping", "-c", "user.email=shipping@example.org", "commit", "--quiet", "-m", title)
	return y.git("rev-parse", "HEAD")
}

func (y *yard) agent(id string) *exec.Cmd {
	path := filepath.Join(y.dir, id+".yaml")
	config := strings.NewReplacer("dev-0", id, "https://127.0.0.1:8443", y.controlOrigins[y.secondary], "/etc/gantry-controller-tls", y.identity(id), "https://example.org/shipping/parcel-tracker.git", y.source,
		"namespace: shipping", "namespace: "+id).Replace(testpki.ExternalConfig(file(y.t, "../examples/local/controller.yaml")))
	if id == "dev-0" {
		config += fmt.Sprintf(`      - workload.yaml
  gateway:
    repository: shipping/gateway
    ref: refs/heads/main
    url: %s
    namespace: dev-0
    chart: chart
    valueFiles: [defaults.yaml, gateway.yaml]
upgrade:
  namespace: control
  deployment: gantry
  container: controller
  candidates:
    0.3.0:
      binary: %s
      image: %s
      sha256: %s
`, y.source, os.Getenv("GANTRY_TEST_CANDIDATE"), y.newImage, y.hash)
	}
	config += "kubeconfig: " + y.config + "\n"
	write(y.t, path, config)
	return y.start("controller", path, origin(y.t), "GANTRY_DEV_0="+y.tokens[id])
}

// envtest has a real API server and etcd, but no kubelets or Deployment
// controller. Supply the status update explicitly after checking the spec.
func (y *yard) setReady(ctx context.Context, d *appsv1.Deployment) {
	y.t.Helper()
	c := y.kube.AppsV1().Deployments(d.Namespace)
	require.NoError(y.t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := c.Get(ctx, d.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		require.Equal(y.t, d.UID, current.UID)
		require.Equal(y.t, d.Generation, current.Generation)
		n := *current.Spec.Replicas
		current.Status = appsv1.DeploymentStatus{ObservedGeneration: current.Generation, Replicas: n, UpdatedReplicas: n, AvailableReplicas: n, ReadyReplicas: n}
		_, err = c.UpdateStatus(ctx, current, metav1.UpdateOptions{})
		return err
	}))
}
func (y *yard) syncWorkload(ctx context.Context, kind string) {
	ns, name := "dev-0", "tracking"
	if kind == "upgrade" {
		ns, name = "control", "gantry"
	}
	d, err := y.kube.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil || d.Generation == d.Status.ObservedGeneration {
		return
	}
	if kind == "upgrade" {
		require.Equal(y.t, y.newImage, d.Spec.Template.Spec.Containers[0].Image)
		assert.NotEmpty(y.t, d.Annotations["gantry.dev/preview-proof"])
		assert.Equal(y.t, y.oldImage, d.Annotations["gantry.dev/prior-image"])
	} else {
		assert.Len(y.t, d.Spec.Template.Spec.Containers[0].Env, 2)
	}
	y.setReady(ctx, d)
}

func (y *yard) settle(receipt document, kind string) []document {
	y.t.Helper()
	ctx, cancel := context.WithTimeout(y.t.Context(), 45*time.Second)
	defer cancel()
	var jobs []document
	y.waitFor(ctx, func(v document) bool {
		if kind == "deploy" || kind == "upgrade" {
			y.syncWorkload(ctx, kind)
		}
		jobs = nil
		for _, raw := range v["jobs"].([]any) {
			job := raw.(document)
			if job["release"] != receipt["release"] {
				continue
			}
			require.NotEqualf(y.t, "failed", job["status"], "failed job: %v", job)
			if job["status"] == "succeeded" {
				jobs = append(jobs, job)
			}
		}
		return len(jobs) == len(receipt["clusters"].([]any))
	})
	return jobs
}

func (y *yard) awaitConnections() {
	ctx, cancel := context.WithTimeout(y.t.Context(), 20*time.Second)
	defer cancel()
	y.waitFor(ctx, func(v document) bool {
		online := 0
		for _, raw := range v["clusters"].([]any) {
			c := raw.(document)
			if c["version"] != "" && c["id"] != "live-0" {
				online++
			}
		}
		return online == 3
	})
}

func (y *yard) verifyRollback(body document) {
	t := y.t
	receipt := y.post("clusters/dev-0/upgrades", body, 200)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	deployments := y.kube.AppsV1().Deployments("control")
	injected, reverted := false, false
	y.waitFor(ctx, func(v document) bool {
		d, err := deployments.Get(ctx, "gantry", metav1.GetOptions{})
		require.NoError(t, err)
		if !injected && d.Spec.Template.Spec.Containers[0].Image == y.newImage {
			d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Conditions: []appsv1.DeploymentCondition{
				{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"},
			}}
			_, err = deployments.UpdateStatus(ctx, d, metav1.UpdateOptions{})
			require.NoError(t, err)
			injected = true
		}
		if injected && !reverted && d.Spec.Template.Spec.Containers[0].Image == y.oldImage {
			assert.Equal(t, "rollback-"+receipt["release"].(string), d.Annotations["gantry.dev/rollout"])
			y.setReady(ctx, d)
			reverted = true
		}
		for _, raw := range v["jobs"].([]any) {
			job := raw.(document)
			if job["release"] != receipt["release"] || job["finished"] == float64(0) {
				continue
			}
			require.Equal(t, "failed", job["status"])
			assert.Equal(t, "rolled_back", job["result"].(document)["code"])
			return true
		}
		return false
	})
	require.True(t, injected && reverted)
	t.Log("controller failure reverted only its original digest and waited for supplied readiness")
}
