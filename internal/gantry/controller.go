package gantry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type agent struct {
	watches        map[string]*scaleWatch
	config         *controllerConfig
	http           *http.Client
	kube           dynamic.Interface
	discovery      discovery.DiscoveryInterface
	connected      atomic.Int64
	receiptRetries atomic.Int64
	leases         chan activeLease
	renders        chan struct{}
	checkpoints    chan struct{}
	decisions      chan struct{}
	evaluations    chan struct{}
	samples        chan sampleCall
}

func runController(ctx context.Context, cfg *controllerConfig) error {
	credentials := &controllerCredentials{files: cfg.ControllerTLS, cluster: cfg.Cluster}
	if !cfg.ControllerTLS.managed() {
		if _, err := credentials.load(); err != nil {
			return fmt.Errorf("controllerTLS: %w", err)
		}
	}
	if u := cfg.Upgrade; u != nil && u.Candidates[version] != nil {
		path, err := os.Executable()
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		actual, err := fileHash(f)
		_ = f.Close()
		if err != nil || actual != u.Candidates[version].SHA256 {
			return errors.New("running controller differs from its approved binary")
		}
	}
	var kc *rest.Config
	var err error
	if cfg.Kubeconfig != "" {
		kc, err = clientcmd.BuildConfigFromFlags("", cfg.Kubeconfig)
	} else {
		kc, err = rest.InClusterConfig()
	}
	if err != nil {
		return errors.New("provide an explicit kubeconfig or an in-cluster service account")
	}
	kc.Timeout = 15 * time.Second
	kc.QPS, kc.Burst = float32(cfg.KubernetesQPS), cfg.KubernetesBurst
	kc.UserAgent = "gantry-controller/" + version
	client, err := dynamic.NewForConfig(kc)
	if err != nil {
		return errors.New("cannot create Kubernetes client")
	}
	d, err := discovery.NewDiscoveryClientForConfig(kc)
	if err != nil {
		return errors.New("cannot create Kubernetes discovery client")
	}
	a := &agent{config: cfg, http: credentials.client(), kube: client, discovery: d, renders: make(chan struct{}, cfg.RenderWorkers)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := credentials.load(); err != nil || time.Now().Unix()-a.connected.Load() > 65 {
			http.Error(w, "disconnected", http.StatusServiceUnavailable)
			return
		}
		health(w, r)
	})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if cfg.ControllerTLS.managed() {
		store := newIdentityStore(cfg.ControllerTLS, client)
		if _, err := credentials.readIdentity(ctx, store); err != nil {
			return fmt.Errorf("controllerTLS: %w", err)
		}
		done := make(chan struct{})
		go func() { defer close(done); credentials.maintainIdentity(ctx, store, cfg) }()
		defer func() { cancel(); <-done }()
	}
	for _, b := range cfg.Applications {
		if b.ScaleTarget == "" {
			continue
		}
		// Long-lived list/watch streams must not inherit the ordinary
		// request timeout. The watch and list have their own deadlines.
		streams := rest.CopyConfig(kc)
		streams.Timeout = 0
		client, err := dynamic.NewForConfig(streams)
		if err != nil {
			return errors.New("cannot create autoscaling client")
		}
		changes, err := metadata.NewForConfig(streams)
		if err != nil {
			return errors.New("cannot create rollout deployment watcher")
		}
		done := make(chan struct{})
		a.watches = a.scaleSources(client, changes)
		go func() { defer close(done); a.runScaleWatches(ctx) }()
		defer func() { cancel(); <-done }()
		break
	}
	exit := make(chan error, 1)
	go func() { exit <- serve(ctx, cfg.Listen, mux); cancel() }()
	a.loop(ctx)
	return <-exit
}

var errHubUnavailable = errors.New("hub unreachable")

func (a *agent) call(ctx context.Context, op string, request, reply any) error {
	// A single busy cluster must leave capacity for other sites. Only
	// throttle individual writes. Readiness, analysis and restoration
	// run independently, and renewals never queue behind these calls.
	var slots chan struct{}
	if op == "samples" {
		slots = a.decisions
	}
	if op == "prepare" || op == "progress" {
		slots = a.checkpoints
		if req, ok := request.(progressRequest); ok && a.decisions != nil {
			// A large wave of new preparations must not age out the
			// evidence or delay an already running service's rollback.
			switch req.Action {
			case "sample", "confirm", "confirmPreview", "abort", "restore":
				slots = a.decisions
			}
		}
	}
	if slots != nil {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", a.config.HubURL+"/api/v1/controller/"+op, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if op == "ack" {
		req.Header.Set("X-Gantry-Ack-Replay", "allow")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.config.token)
	resp, err := a.http.Do(req)
	if err != nil {
		if errors.Is(err, errControllerTLS) {
			return errControllerTLS
		}
		return errHubUnavailable
	}
	defer closeResource(resp.Body)
	if resp.StatusCode != 200 {
		if op == "samples" && resp.StatusCode == http.StatusNotFound {
			return errNoSamples
		}
		if resp.StatusCode == http.StatusUnauthorized {
			a.connected.Store(0)
		}
		if resp.StatusCode >= 500 || resp.StatusCode == 429 {
			return fmt.Errorf("%w (HTTP %d)", errHubUnavailable, resp.StatusCode)
		}
		return fmt.Errorf("hub returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return errHubUnavailable
	}
	if len(raw) == 0 && op != "next" {
		// Only an idle receive has nothing to say. Every other operation
		// confirms a committed write in its body. A hub that stopped before
		// answering must not look like a granted lease or a stored receipt.
		return fmt.Errorf("%w (empty reply)", errHubUnavailable)
	}
	if reply != nil && len(raw) > 0 {
		if err = json.Unmarshal(raw, reply); err != nil {
			return errors.New("invalid hub response")
		}
	}
	a.connected.Store(time.Now().Unix())
	return nil
}

func (a *agent) loop(ctx context.Context) {
	err := a.dispatch(ctx, func(ctx context.Context, item work) error {
		out, err := a.process(ctx, item, a.execute)
		if err != nil {
			slog.Warn("receipt not confirmed", "release", item.Release, "application", item.Application, "error", err)
		} else {
			slog.Info("work completed", "release", item.Release, "application", item.Application, "kind", item.Kind, "success", out.Success, "code", out.Code)
		}
		return nil
	}, func(err error) { slog.Warn("controller disconnected", "error", err) })
	if err != nil {
		slog.Error("controller stopped receiving work", "error", err)
	}
}

// One held receive per replica, even when idle. The database grants at
// most one lease per (cluster, application) across all replicas. Immediately
// ask for another eligible service while existing jobs wait for readiness,
// collect metrics, or restore traffic. Shutdown waits for every worker.
func (a *agent) dispatch(parent context.Context, handle func(context.Context, work) error, disconnected func(error)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)
	if p := a.config.Prometheus; p != nil && p.client != nil {
		defer p.client.CloseIdleConnections()
	}
	a.leases = make(chan activeLease, maxRenewals)
	a.checkpoints = make(chan struct{}, 3)
	a.decisions = make(chan struct{}, 3)
	// Wait for capacity before sampling, never after collecting a wave of
	// time-sensitive evidence. No slot is held between observations.
	a.evaluations = make(chan struct{}, maxSamples)
	a.samples = make(chan sampleCall, maxSamples)
	for range 2 {
		g.Go(func() error { a.sendSamples(ctx); return nil })
	}
	g.Go(func() error { a.keepLeases(ctx); return nil })
	info := heartbeat{Version: version}
	if a.config.Upgrade != nil {
		info.Candidates = a.config.Upgrade.Candidates
		if a.config.Upgrade.GitLab {
			info.ReleaseBinary = binaryName()
		}
	}
	delay := time.Second
	for ctx.Err() == nil {
		var item work
		info.Register = a.connected.Load() == 0
		err := a.call(ctx, "next", info, &item)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			disconnected(err)
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
			delay = min(15*time.Second, delay*2)
			continue
		}
		delay = time.Second
		if item.Seq == 0 {
			continue
		}
		if item.Cluster != a.config.Cluster || item.Lease == "" {
			disconnected(errors.New("invalid queue binding"))
			continue
		}
		g.Go(func() error { return handle(ctx, item) })
	}
	cancel()
	return g.Wait()
}

func (a *agent) process(parent context.Context, item work, execute func(context.Context, work) result) (result, error) {
	ctx, cancel := context.WithTimeout(parent, item.attemptBudget())
	defer cancel()
	// A held response may arrive after its lease expired. Verify it
	// immediately, then let the replica renew live service leases together.
	guard, stop := context.WithTimeout(ctx, leaseDuration/2)
	started := time.Now()
	err := a.call(guard, "renew", item.ticket, nil)
	stop()
	if err != nil {
		return result{}, err
	}
	execution, finish := context.WithCancel(ctx)
	defer finish()
	remaining := time.Until(started.Add(localLeaseLimit))
	if remaining <= 0 {
		return result{}, errors.New("lease verification arrived too late")
	}
	expiry := time.AfterFunc(remaining, finish)
	defer expiry.Stop()
	select {
	case a.leases <- activeLease{ticket: item.ticket, ctx: execution, cancel: finish, expiry: expiry}:
	case <-execution.Done():
		return result{}, execution.Err()
	}
	if err := execution.Err(); err != nil {
		return result{}, err
	}
	out := execute(execution, item)
	err = execution.Err()
	finish()
	if err != nil {
		return out, err
	}
	if out.retry {
		return out, errors.New("rollout checkpoint pending, resume on the next lease")
	}
	for n := range 2 {
		if n > 0 {
			a.receiptRetries.Add(1)
		}
		guard, stop := context.WithTimeout(ctx, 8*time.Second)
		err = a.call(guard, "ack", acknowledgement{ticket: item.ticket, Result: out}, nil)
		stop()
		if !errors.Is(err, errHubUnavailable) || ctx.Err() != nil {
			break
		}
	}
	return out, err
}

func failed(code string) result { return result{Code: code} }

func (a *agent) execute(ctx context.Context, item work) result {
	kube, err := a.discovery.ServerVersion()
	if err != nil {
		return failed("discovery_failed")
	}
	switch item.Kind {
	case "deploy":
		if item.Install == nil || item.Install.Application != item.Application || item.Revision != item.Install.Revision {
			return failed("invalid_job")
		}
		if item.Rollout != nil && item.Progress != nil {
			switch item.Progress.Phase {
			case "rolled_back":
				return failed(item.Progress.Reason)
			case "reverting":
				return a.recoverRoute(ctx, item)
			}
		}
		return a.deploy(ctx, item, kube.GitVersion)
	case "preview", "upgrade":
		return a.compare(ctx, item, kube.GitVersion)
	default:
		return failed("invalid_job")
	}
}

// Helm runs in a subprocess with a 256 MiB memory target. Limit only
// simultaneous source checkouts and renders, never a service's rollout.
// Remove the working tree before waiting for application health.
func (a *agent) renderDeployment(ctx context.Context, item work, kubeVersion string, timing *stageTiming) (objects, string, string) {
	clock := time.Now()
	if a.renders != nil {
		select {
		case a.renders <- struct{}{}:
			defer func() { <-a.renders }()
		case <-ctx.Done():
			return nil, "", "cancelled"
		}
	}
	timing.RenderWaitMs = lap(&clock)
	app := *item.Install
	dir, err := os.MkdirTemp("", "gantry-")
	if err != nil {
		return nil, "", "workspace_failed"
	}
	defer removeWorkingTree(dir)
	input, hash, err := source(ctx, dir, a.config, app, kubeVersion, item.Previous)
	timing.SourceMs = lap(&clock)
	if err != nil {
		slog.Warn("source preparation failed", "application", app.Application, "stage", err)
		return nil, "", "source_failed"
	}
	objs, err := input.run(ctx, nil, version)
	if err != nil {
		return nil, "", "render_failed"
	}
	again, err := input.run(ctx, nil, version)
	if err != nil || again.hash() != objs.hash() {
		return nil, "", "unstable_render"
	}
	timing.RenderMs = lap(&clock)
	return objs, hash, ""
}

func (a *agent) deploy(ctx context.Context, item work, kubeVersion string) (out result) {
	timing := &stageTiming{}
	defer func() { out.Timing = timing }()
	objs, hash, code := a.renderDeployment(ctx, item, kubeVersion, timing)
	if code != "" {
		return failed(code)
	}
	app := *item.Install
	clock := time.Now()
	if item.Rollout != nil {
		return a.deliver(ctx, item, objs, hash, timing)
	}
	if _, scaling := a.scaleFor(item.Application); item.Stable != nil || scaling {
		return failed("layout_changed")
	}
	ids := sortedKeys(objs)
	if !containsAll(ids, app.Objects) {
		return failed("prune_requires_review")
	}
	if err := a.apply(ctx, objs, preflight); err != nil {
		return failed("dry_run_failed")
	}
	if err := a.call(ctx, "prepare", intent{ticket: item.ticket, Objects: ids}, nil); err != nil {
		return failed("apply_unconfirmed")
	}
	timing.PreflightMs = lap(&clock)
	if err := a.apply(ctx, objs, commitApply); err != nil {
		return failed("apply_failed")
	}
	timing.ApplyMs = lap(&clock)
	if err := a.waitForReady(ctx, objs); err != nil {
		timing.ReadyMs = lap(&clock)
		return failed("readiness_failed")
	}
	timing.ReadyMs = lap(&clock)
	return result{Success: true, Code: "applied", Objects: ids, ManifestHash: objs.hash(), InputHash: hash}
}
