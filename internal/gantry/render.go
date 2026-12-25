package gantry

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"
	"time"

	"helm.sh/helm/v4/pkg/chart/common"
	commonutil "helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

const ownerKey = "gantry.dev/application"
const clusterKey = "gantry.dev/cluster"

var supported = map[string]schema.GroupVersionResource{
	"v1/ConfigMap":                           {Version: "v1", Resource: "configmaps"},
	"v1/Service":                             {Version: "v1", Resource: "services"},
	"apps/v1/Deployment":                     {Group: "apps", Version: "v1", Resource: "deployments"},
	"apps/v1/StatefulSet":                    {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"apps/v1/DaemonSet":                      {Group: "apps", Version: "v1", Resource: "daemonsets"},
	"autoscaling/v2/HorizontalPodAutoscaler": {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},
	"policy/v1/PodDisruptionBudget":          {Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"},
}

type objects map[string]*unstructured.Unstructured
type output struct {
	RolloutScaleAPI string  `json:"rolloutScaleAPI,omitempty"`
	Version         string  `json:"version"`
	Objects         objects `json:"objects"`
}

func (o objects) hash() string {
	data, _ := json.Marshal(o)
	return digest(data)
}
func gvr(o *unstructured.Unstructured) schema.GroupVersionResource {
	return supported[o.GetAPIVersion()+"/"+o.GetKind()]
}
func objectID(o *unstructured.Unstructured) string {
	return o.GetKind() + "/" + o.GetNamespace() + "/" + o.GetName()
}

func renderFromStdin(ctx context.Context) error {
	var input renderInput
	d := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil {
		return errors.New("invalid render input")
	}
	objs, err := input.render(ctx)
	if err != nil {
		return errors.New("chart rendering failed")
	}
	return json.NewEncoder(os.Stdout).Encode(output{Version: version, Objects: objs, RolloutScaleAPI: scaleGVR.GroupVersion().String()})
}

func (input renderInput) render(ctx context.Context) (objects, error) {
	chart, err := loader.LoadDir(filepath.Join(input.Root, input.Chart))
	if err != nil {
		return nil, err
	}
	if len(chart.CRDObjects()) != 0 || chart.Metadata.Type == "library" {
		return nil, errors.New("unsupported chart type or CRDs")
	}
	if len(chart.Metadata.Dependencies) > 0 && len(chart.Dependencies()) < len(chart.Metadata.Dependencies) {
		return nil, errors.New("vendor all dependencies")
	}
	values := common.Values{}
	for _, file := range input.Values {
		raw, err := os.ReadFile(filepath.Join(input.Root, file))
		if err != nil {
			return nil, err
		}
		if _, err = yaml.YAMLToJSONStrict(raw); err != nil {
			return nil, err
		}
		next, err := common.ReadValues(raw)
		if err != nil {
			return nil, err
		}
		values = commonutil.MergeTables(next, values)
	}
	// This reserved value allows charts to declare renderer-sensitive behavior.
	// Both versions otherwise receive the exact same tree and ordered overlays.
	values = commonutil.MergeTables(map[string]any{"global": map[string]any{"gantry": map[string]any{"controllerVersion": version}}}, values)
	if err = chartutil.ProcessDependencies(chart, values); err != nil {
		return nil, err
	}
	caps := common.DefaultCapabilities.Copy()
	kube, err := common.ParseKubeVersion(input.KubeVersion)
	if err != nil {
		return nil, err
	}
	caps.KubeVersion = *kube
	if v := chart.Metadata.KubeVersion; v != "" && !chartutil.IsCompatibleRange(v, kube.Version) {
		return nil, errors.New("unsupported Kubernetes version")
	}
	rel := common.ReleaseOptions{Name: input.Application, Namespace: input.Namespace, IsInstall: true, Revision: 1}
	params, err := commonutil.ToRenderValues(chart, values, rel, caps)
	if err != nil {
		return nil, err
	}
	e := engine.Engine{CustomTemplateFuncs: template.FuncMap{
		"lookup": func(...any) (any, error) { return nil, errors.New("live lookup is unsupported") },
	}}
	files, err := e.RenderWithContext(ctx, chart, params)
	if err != nil {
		return nil, err
	}
	out := objects{}
	for _, name := range sortedKeys(files) {
		if strings.HasSuffix(name, "/NOTES.txt") {
			continue
		}
		r := k8syaml.NewYAMLReader(bufio.NewReader(strings.NewReader(files[name])))
		for {
			doc, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			data, err := yaml.YAMLToJSONStrict(doc)
			if err != nil {
				return nil, err
			}
			if string(data) == "null" {
				continue
			}
			u := new(unstructured.Unstructured)
			if err = u.UnmarshalJSON(data); err != nil {
				return nil, err
			}
			if err = input.validateObject(u); err != nil {
				return nil, err
			}
			id := objectID(u)
			if _, exists := out[id]; exists {
				return nil, errors.New("duplicate resource")
			}
			out[id] = u
		}
	}
	if len(out) == 0 || len(out) > 256 {
		return nil, errors.New("chart must render 1 to 256 supported objects")
	}
	return out, nil
}

func (input renderInput) validateObject(u *unstructured.Unstructured) error {
	if u == nil || gvr(u).Empty() || len(validation.IsDNS1123Subdomain(u.GetName())) != 0 ||
		u.GetNamespace() != "" && u.GetNamespace() != input.Namespace || u.GetAnnotations()["helm.sh/hook"] != "" ||
		u.GetUID() != "" || u.GetResourceVersion() != "" || len(u.GetOwnerReferences()) != 0 || len(u.GetFinalizers()) != 0 ||
		len(u.GetManagedFields()) != 0 || u.Object["status"] != nil {
		return errors.New("unsupported resource or namespace")
	}
	u.SetNamespace(input.Namespace)
	labels := u.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[ownerKey] = input.Application
	labels[clusterKey] = input.Cluster
	u.SetLabels(labels)
	return nil
}

func fileHash(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (input renderInput) run(ctx context.Context, release *candidate, expected string) (objects, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var files []*os.File
	if release != nil {
		f, err := os.Open(release.Binary)
		if err != nil {
			return nil, err
		}
		defer closeResource(f)
		current, err := fileHash(f)
		if err != nil || current != release.SHA256 {
			return nil, errors.New("candidate digest mismatch")
		}
		// Linux executes the same open inode that was hashed, even on rename.
		if runtime.GOOS != "linux" {
			return nil, errors.New("candidate comparison requires Linux")
		}
		path = "/proc/self/fd/3"
		files = []*os.File{f}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var stdout limitedBuffer
	cmd := exec.CommandContext(ctx, path, "render")
	cmd.Dir = input.Root
	cmd.Env = []string{"LANG=C", "GOMAXPROCS=2", "GOMEMLIMIT=256MiB"}
	cmd.WaitDelay = 2 * time.Second
	cmd.ExtraFiles = files
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = &stdout
	if err = cmd.Run(); err != nil {
		return nil, errors.New("renderer failed")
	}
	var o output
	if json.Unmarshal(stdout.Bytes(), &o) != nil || o.Version != expected || len(o.Objects) == 0 || len(o.Objects) > 256 {
		return nil, errors.New("invalid renderer response")
	}
	// A render-only comparison must reject an older candidate that
	// would stop reconciling the cluster's existing scale targets.
	if input.requireScaling && o.RolloutScaleAPI != scaleGVR.GroupVersion().String() {
		return nil, errors.New("candidate lacks rollout scale support")
	}
	for id, u := range o.Objects {
		if input.validateObject(u) != nil || id != objectID(u) {
			return nil, errors.New("invalid renderer object")
		}
	}
	return o.Objects, nil
}

func verifyExecutable(ctx context.Context, c *candidate, v string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	f, err := os.Open(c.Binary)
	if err != nil {
		return false
	}
	defer closeResource(f)
	hash, err := fileHash(f)
	if err != nil || hash != c.SHA256 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "version")
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = []string{"LANG=C"}
	var stdout limitedBuffer
	cmd.Stdout = &stdout
	return cmd.Run() == nil && strings.TrimSpace(stdout.String()) == v
}
