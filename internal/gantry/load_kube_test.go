//go:build loadtest

package gantry

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type loadKube struct {
	repo      string
	client    dynamic.Interface
	discovery discovery.DiscoveryInterface
}

func (l *loadRun) setupKube(t *testing.T) {
	t.Helper()
	k := &loadKube{repo: filepath.Join(l.dir, "repo")}
	l.kube = k
	require.NoError(t, os.MkdirAll(filepath.Join(k.repo, "chart/templates"), 0700))
	write := func(path, contents string) {
		require.NoError(t, os.WriteFile(filepath.Join(k.repo, path), []byte(contents), 0600))
	}
	runGit := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = k.repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + l.dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q", "--initial-branch=main")
	write("chart/Chart.yaml", "apiVersion: v2\nname: parcel\nversion: 0.1.0\n")
	write("chart/templates/config.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
data:
  site: {{ .Release.Namespace | quote }}
  revision: {{ .Values.revision | quote }}
`)
	for _, rev := range []string{"initial", "updated"} {
		for i := range l.Apps {
			if rev == "initial" || i < l.Changes {
				write(loadApp(i)+".yaml", "revision: "+rev+"\n")
			}
		}
		runGit("add", "--all")
		runGit("-c", "user.name=Gantry", "-c", "user.email=lab@example.org", "commit", "-qm", rev)
		l.commits = append(l.commits, runGit("rev-parse", "HEAD"))
	}
	// Keep main at the deployed baseline until the measured branch update.
	runGit("update-ref", "refs/heads/main", l.commits[0], l.commits[1])
	local := false
	server := &envtest.Environment{UseExistingCluster: &local}
	cfg, err := server.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, server.Stop()) })
	// Share one transport. Fixed execution slots limit the local generator.
	cfg.QPS = -1
	cfg.Timeout = 15 * time.Second
	k.client, err = dynamic.NewForConfig(cfg)
	require.NoError(t, err)
	k.discovery, err = discovery.NewDiscoveryClientForConfig(cfg)
	require.NoError(t, err)
	g, ctx := errgroup.WithContext(t.Context())
	g.SetLimit(16)
	for i := range l.Clusters {
		g.Go(func() error {
			id := loadID(i)
			ns := &unstructured.Unstructured{}
			ns.SetAPIVersion("v1")
			ns.SetKind("Namespace")
			ns.SetName(id)
			if _, err := k.client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).Create(ctx, ns, metav1.CreateOptions{}); err != nil {
				return err
			}
			res := k.client.Resource(supported["v1/ConfigMap"]).Namespace(id)
			for j := range l.Apps {
				name := loadApp(j)
				cm := &unstructured.Unstructured{Object: map[string]any{"data": map[string]any{"site": id, "revision": "initial"}}}
				cm.SetAPIVersion("v1")
				cm.SetKind("ConfigMap")
				cm.SetName(name)
				cm.SetNamespace(id)
				cm.SetLabels(map[string]string{clusterKey: id, ownerKey: name})
				if _, err := res.Apply(ctx, name, cm, metav1.ApplyOptions{FieldManager: "gantry-" + name}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	require.NoError(t, g.Wait())
}

func (k *loadKube) publish(ctx context.Context, before, after string) error {
	cmd := exec.CommandContext(ctx, "git", "update-ref", "refs/heads/main", after, before)
	cmd.Dir = k.repo
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + k.repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	return cmd.Run()
}

func (k *loadKube) bind(a *agent, apps int) {
	a.kube, a.discovery = k.client, k.discovery
	a.config.Applications = map[string]*binding{}
	for j := range apps {
		a.config.Applications[loadApp(j)] = &binding{Repository: "shipping/parcel", Ref: "refs/heads/main", URL: k.repo, Chart: "chart", Namespace: a.config.Cluster, ValueFiles: []string{loadApp(j) + ".yaml"}}
	}
}

func (k *loadKube) validate(ctx context.Context, w work) error {
	obj, err := k.client.Resource(supported["v1/ConfigMap"]).Namespace(w.Cluster).Get(ctx, w.Application, metav1.GetOptions{})
	if err != nil {
		return err
	}
	data, _, err := unstructured.NestedStringMap(obj.Object, "data")
	if err != nil || data["site"] != w.Cluster || data["revision"] != "updated" || obj.GetLabels()[ownerKey] != w.Application || obj.GetLabels()[clusterKey] != w.Cluster {
		return fmt.Errorf("ConfigMap validation failed")
	}
	return nil
}

// A second, independent pass outside the timed window also checks every
// untouched installation and every offline destination for collateral writes.
func (l *loadRun) verifyInventory(ctx context.Context) (int, error) {
	want := make(map[string]string, l.Clusters*l.Apps)
	for i := range l.Clusters {
		for j := range l.Apps {
			version := "initial"
			if i < l.Clusters-l.Offline && j < l.Changes {
				version = "updated"
			}
			want[loadID(i)+"/"+loadApp(j)] = version
		}
	}
	query := metav1.ListOptions{LabelSelector: ownerKey, Limit: 500}
	count := 0
	for {
		page, err := l.kube.client.Resource(supported["v1/ConfigMap"]).List(ctx, query)
		if err != nil {
			return count, err
		}
		for _, cm := range page.Items {
			key := cm.GetNamespace() + "/" + cm.GetName()
			values, ok, err := unstructured.NestedStringMap(cm.Object, "data")
			if err != nil || !ok || want[key] == "" || values["revision"] != want[key] || values["site"] != cm.GetNamespace() ||
				cm.GetLabels()[ownerKey] != cm.GetName() || cm.GetLabels()[clusterKey] != cm.GetNamespace() {
				return count, fmt.Errorf("unexpected inventory for %s", key)
			}
			delete(want, key)
			count++
		}
		if query.Continue = page.GetContinue(); query.Continue == "" {
			break
		}
	}
	if len(want) != 0 {
		return count, fmt.Errorf("missing %d installations", len(want))
	}
	return count, nil
}
