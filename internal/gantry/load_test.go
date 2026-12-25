//go:build loadtest

// The load generator runs as a test so it can use the real private lease,
// mTLS, renderer and apply code without exposing a simulator in the product.
package gantry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestMain(m *testing.M) {
	// renderInput.run executes its own binary under the renderer limits.
	if len(os.Args) == 2 && os.Args[1] == "render" {
		if renderFromStdin(context.Background()) != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// Keep the default short. Long deadlines are opt-in for soak tests.
const maxLoadSeconds = 12 * 60 * 60

type loadOptions struct {
	PostgresSocket bool   `json:"postgresSocket,omitempty"`
	HubCPUs        int    `json:"hubGomaxprocs,omitempty"`
	DriverCPUs     int    `json:"driverGomaxprocs"`
	Profile        string `json:"profile"`
	Clusters       int    `json:"clusters"`
	Apps           int    `json:"applicationsPerCluster"`
	Changes        int    `json:"changes"`
	Hubs           int    `json:"hubs"`
	Replicas       int    `json:"replicas"`
	Offline        int    `json:"offline"`
	LostAcks       int    `json:"lostAcks"`
	Workers        int    `json:"executionSlots"`
	PushWorkers    int    `json:"webhookConcurrency"`
	DelayMs        int    `json:"simulatedWorkMs"`
	DeadlineSec    int    `json:"deadlineSeconds"`
	BudgetMs       int    `json:"budgetMs"`
	MinParallel    int    `json:"minParallel"`
	Strategy       string `json:"strategy,omitempty"`
	Fast           bool   `json:"accelerated,omitempty"`
	Unhealthy      int    `json:"unhealthy,omitempty"`
	PromLocal      bool   `json:"prometheusLocal,omitempty"`
	SiteWorkers    int    `json:"prometheusWorkersPerCluster,omitempty"`
	PromWorkers    int    `json:"prometheusWorkers,omitempty"`
	PromServers    int    `json:"prometheusServers,omitempty"`
	PromCPUs       int    `json:"prometheusGomaxprocs,omitempty"`
	ScrapeSeconds  int    `json:"counterIntervalSeconds,omitempty"`
}

type loadRun struct {
	loadOptions
	calls                                   map[string]*callCounters
	t                                       *testing.T
	dir, db, hubConfig, bin, token          string
	admin, control, secrets, hooks, commits []string
	agents                                  []*agent
	api                                     *http.Client
	kube                                    *loadKube
	metrics                                 *metricLoad
	errCount                                atomic.Int64
}

func loadInt(t *testing.T, key string, fallback, low, high int) int {
	t.Helper()
	v := os.Getenv("GANTRY_LOAD_" + key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	require.NoError(t, err, key)
	require.Truef(t, n >= low && n <= high, "%s must be in [%d, %d]", key, low, high)
	return n
}

func newLoadRun(t *testing.T) *loadRun {
	t.Helper()
	o := loadOptions{Profile: os.Getenv("GANTRY_LOAD_PROFILE")}
	if o.Profile == "" {
		o.Profile = "protocol"
	}
	require.Contains(t, []string{"protocol", "kubernetes", "prometheus"}, o.Profile)
	o.PostgresSocket = loadInt(t, "PG_SOCKET", 0, 0, 1) == 1
	o.HubCPUs = loadInt(t, "HUB_CPUS", 0, 0, 256)
	o.DriverCPUs = runtime.GOMAXPROCS(0)
	o.Clusters = loadInt(t, "CLUSTERS", 1000, 1, 1000)
	// Keep the existing 100,000-installation ceiling while supporting dense clusters.
	o.Apps = loadInt(t, "APPS", 50, 1, min(5000, 100000/o.Clusters))
	o.Changes = loadInt(t, "CHANGES", 1, 1, o.Apps)
	o.PushWorkers = loadInt(t, "PUSH_WORKERS", min(64, o.Changes), 1, o.Changes)
	o.MinParallel = loadInt(t, "MIN_PARALLEL", 1, 1, o.Changes)
	o.BudgetMs = loadInt(t, "BUDGET_MS", 0, 0, 1000*maxLoadSeconds)
	o.Hubs = loadInt(t, "HUBS", 2, 1, 4)
	o.Replicas = loadInt(t, "REPLICAS", 1, 1, 2)
	o.Offline = loadInt(t, "OFFLINE", 0, 0, o.Clusters-1)
	o.LostAcks = loadInt(t, "LOST_ACKS", 0, 0, o.Clusters-o.Offline)
	deadline := 180
	if o.Profile == "prometheus" {
		o.Strategy = os.Getenv("GANTRY_LOAD_STRATEGY")
		if o.Strategy == "" {
			o.Strategy = ab
		}
		require.Contains(t, []string{ab, blueGreen}, o.Strategy)
		o.Fast = loadInt(t, "FAST", 0, 0, 1) == 1
		o.Unhealthy = loadInt(t, "UNHEALTHY", 0, 0, o.Clusters-o.Offline)
		o.PromLocal = loadInt(t, "PROM_LOCAL", 0, 0, 1) == 1
		if o.PromLocal {
			o.PromCPUs = loadInt(t, "PROM_CPUS", 4, 1, 256)
		} else {
			require.Empty(t, os.Getenv("GANTRY_LOAD_PROM_CPUS"), "PROM_CPUS requires PROM_LOCAL=1")
		}
		o.PromWorkers = loadInt(t, "PROM_WORKERS", 0, 0, o.Clusters*o.Changes)
		o.SiteWorkers = loadInt(t, "PROM_WORKERS_PER_CLUSTER", 0, 0, o.Changes)
		require.False(t, o.PromWorkers > 0 && o.SiteWorkers > 0, "choose a fleet or per-cluster sampling limit")
		o.PromServers = loadInt(t, "PROM_SERVERS", 1, 1, min(16, o.Clusters))
		maxInterval := 10
		if o.Fast {
			maxInterval = 1
		}
		o.ScrapeSeconds = loadInt(t, "COUNTER_INTERVAL", 1, 1, maxInterval)
		deadline = 600
	}
	o.DeadlineSec = loadInt(t, "DEADLINE", deadline, 1, maxLoadSeconds)
	if o.Profile == "kubernetes" {
		o.Workers = loadInt(t, "WORKERS", min(12, runtime.GOMAXPROCS(0)), 1, 64)
	} else {
		o.Workers = o.Clusters * o.Changes
		if o.Profile == "protocol" {
			o.DelayMs = loadInt(t, "DELAY_MS", 0, 0, 60000)
		}
	}
	bin, err := filepath.Abs("../../dist/gantry")
	require.NoError(t, err)
	_, err = os.Stat(bin)
	require.NoError(t, err, "run task load from the repository root")
	calls := map[string]*callCounters{"next": {}, "progress": {}, "samples": {}, "prepare": {}, "renew": {}, "ack": {}}
	run := &loadRun{loadOptions: o, t: t, calls: calls, bin: bin, dir: t.TempDir(), token: loadSecret(),
		api: &http.Client{Timeout: 50 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{}}}
	t.Cleanup(run.api.CloseIdleConnections)
	return run
}

func loadSecret() string {
	var raw [32]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

func loadID(i int) string  { return fmt.Sprintf("site-%04d", i) }
func loadApp(i int) string { return fmt.Sprintf("parcel-%03d", i) }

// Start an empty database owned by this run. There is deliberately no flag
// for a remote URL, Docker container ID, production hub or kubeconfig.
func (l *loadRun) startHub(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	password := loadSecret()
	const image = "docker.io/library/postgres:17-alpine"
	args := []string{"run", "--rm", "-d", "-e", "POSTGRES_PASSWORD"}
	var dsn string
	if l.PostgresSocket {
		// The enclosing test directory stays private. Only the throwaway
		// server's container user needs write access in this subdirectory.
		socket := filepath.Join(l.dir, "socket")
		require.NoError(t, os.Mkdir(socket, 0700))
		require.NoError(t, os.Chmod(socket, 0777))
		args = append(args, "--network", "none", "-v", socket+":/gantry", image, "-c", "unix_socket_directories=/var/run/postgresql,/gantry")
		dsn = "postgres://postgres:" + password + "@/postgres?sslmode=disable&host=" + url.QueryEscape(socket)
	} else {
		args = append(args, "-p", "127.0.0.1::5432", image)
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
	id, err := cmd.Output()
	require.NoError(t, err)
	l.db = strings.TrimSpace(string(id))
	require.Regexp(t, "^[a-f0-9]{64}$", l.db)
	t.Cleanup(func() { assert.NoError(t, exec.Command("docker", "rm", "--force", l.db).Run()) })
	if !l.PostgresSocket {
		port, err := exec.CommandContext(ctx, "docker", "port", l.db, "5432/tcp").Output()
		require.NoError(t, err)
		addr := strings.TrimSpace(string(port))
		require.Regexp(t, `^127\.0\.0\.1:[0-9]+$`, addr)
		dsn = "postgres://postgres:" + password + "@" + addr + "/postgres?sslmode=disable"
	}
	require.Eventually(t, func() bool {
		return exec.CommandContext(ctx, "docker", "exec", l.db, "pg_isready", "-U", "postgres", "-h", "127.0.0.1").Run() == nil
	}, 30*time.Second, 250*time.Millisecond)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + l.dir, "GANTRY_OPERATOR=" + l.token, "GANTRY_WAKE_SECRET=" + loadSecret(), "GANTRY_CA_KEY=" + loadSecret(), "GANTRY_DATABASE_URL=" + dsn}
	if l.HubCPUs != 0 {
		env = append(env, "GOMAXPROCS="+strconv.Itoa(l.HubCPUs))
	}
	var listeners []net.Listener
	for range l.Hubs {
		for _, dest := range []*[]string{&l.admin, &l.control} {
			s, err := net.Listen("tcp4", "127.0.0.1:0")
			require.NoError(t, err)
			listeners = append(listeners, s)
			*dest = append(*dest, s.Addr().String())
		}
	}
	config, env := l.buildHubConfig(env)
	l.hubConfig = filepath.Join(l.dir, "hub.yaml")
	require.NoError(t, os.WriteFile(l.hubConfig, config, 0600))
	for _, s := range listeners {
		require.NoError(t, s.Close())
	}
	for i := range l.Hubs {
		cmd := exec.Command(l.bin, "hub", "-config", l.hubConfig)
		cmd.Env = append(slices.Clone(env), "GANTRY_LISTEN="+l.admin[i], "GANTRY_CONTROLLER_LISTEN="+l.control[i])
		var logs bytes.Buffer
		cmd.Stderr = &logs
		require.NoError(t, cmd.Start())
		wait := make(chan error, 1)
		go func() { wait <- cmd.Wait() }()
		t.Cleanup(func() {
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-wait:
			case <-time.After(12 * time.Second):
				_ = cmd.Process.Kill()
				<-wait
			}
			if t.Failed() {
				lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
				t.Log(strings.Join(lines[max(0, len(lines)-6):], "\n"))
			}
		})
		require.Eventually(t, func() bool {
			resp, err := l.api.Get("http://" + l.admin[i] + "/readyz")
			if err != nil {
				return false
			}
			defer closeResource(resp.Body)
			return resp.StatusCode == 200
		}, 40*time.Second, 100*time.Millisecond)
	}
}

func (l *loadRun) buildHubConfig(env []string) ([]byte, []string) {
	var cfg strings.Builder
	fmt.Fprintf(&cfg, `apiVersion: gantry.dev/v1alpha1
kind: Hub
revision: 1
autoMigrate: true
publicURL: http://%s
databaseEnv: GANTRY_DATABASE_URL
controllerTLS: {mode: managed, trustDomain: fleet.example.org, serverName: 127.0.0.1}
wakeSecretEnv: GANTRY_WAKE_SECRET
wakePeers: [http://%s]
users:
  operator: {tokenEnv: GANTRY_OPERATOR}
roles:
  admin: {users: ['user:operator'], clusters: ['*'], actions: [view, enroll], applications: ['*']}
  push:
    clusters: ['*']
    actions: [deploy]
    applications: ['*']
    users:
`, l.admin[0], strings.Join(l.admin, ", http://"))
	for i := range l.Changes {
		fmt.Fprintf(&cfg, "      - 'hook:%s'\n", loadApp(i))
	}
	cfg.WriteString("applications:\n")
	for i := range l.Apps {
		fmt.Fprintf(&cfg, "  %s:\n    repository: shipping/parcel\n    ref: refs/heads/main\n    selector: {environment: dev}\n", loadApp(i))
		if i < l.Changes {
			if l.metrics != nil {
				// Reuse policy bytes, never secrets. The real hub validates each
				// application and pins the policy separately in each job.
				if i == 0 {
					fmt.Fprintf(&cfg, "    rollout: &health\n      %s\n", l.metrics.policy)
				} else {
					cfg.WriteString("    rollout: *health\n")
				}
			}
			secret := loadSecret()
			l.hooks = append(l.hooks, secret)
			env = append(env, fmt.Sprintf("HOOK_%d=%s", i, secret))
			fmt.Fprintf(&cfg, "    webhookSecretEnv: HOOK_%d\n", i)
		}
	}
	cfg.WriteString("clusters:\n")
	for i := range l.Clusters {
		secret := loadSecret()
		l.secrets = append(l.secrets, secret)
		env = append(env, fmt.Sprintf("SITE_%d=%s", i, secret))
		fmt.Fprintf(&cfg, "  %s: {group: development, production: false, tokenEnv: SITE_%d, labels: {environment: dev, team: shipping}}\n", loadID(i), i)
	}
	return []byte(cfg.String()), env
}

// Lose the first successful response *after* the real hub commits.
type dropReceipt struct {
	http.RoundTripper
	dropped atomic.Bool
}

func (d *dropReceipt) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.RoundTripper.RoundTrip(req)
	if err == nil && resp.StatusCode == 200 && strings.HasSuffix(req.URL.Path, "/ack") && d.dropped.CompareAndSwap(false, true) {
		closeResource(resp.Body)
		return nil, io.ErrUnexpectedEOF
	}
	return resp, err
}

func (l *loadRun) register(ctx context.Context, i int) error {
	id := loadID(i)
	input, key, err := newRequest(id)
	if err != nil {
		return err
	}
	signed, err := requestCertificate(ctx, l.api, "http://"+l.admin[i%l.Hubs]+"/api/v1/clusters/"+id+"/certificates", l.token, input)
	if err != nil {
		return err
	}
	creds := &controllerCredentials{files: controllerTLSConfig{Mode: "managed", TrustDomain: "fleet.example.org"}, cluster: id}
	_, material, err := creds.assemble(signed, key, nil)
	if err != nil {
		return err
	}
	creds.last.Store(material)
	for j := range l.Replicas {
		cfg := &controllerConfig{Cluster: id, token: l.secrets[i], HubURL: "https://" + l.control[(i+j)%l.Hubs]}
		a := &agent{config: cfg, http: creds.client()}
		a.http.Transport = &requestMonitor{RoundTripper: a.http.Transport, t: l.t, byMethod: l.calls}
		if i < l.LostAcks {
			a.http.Transport = &dropReceipt{RoundTripper: a.http.Transport}
		}
		if l.metrics != nil {
			cfg.Prometheus = &prometheusConfig{URL: l.metrics.urls[i%l.PromServers]}
			if err := cfg.Prometheus.setup(cfg, true); err != nil {
				return err
			}
			client := cfg.Prometheus.client
			client.Transport = &loadQueries{client.Transport.(*http.Transport), l.metrics}
		}
		if l.kube != nil {
			l.kube.bind(a, l.Apps)
		}
		if err = a.call(ctx, "next", heartbeat{Version: version, Register: true}, nil); err != nil {
			return err
		}
		l.agents[i*l.Replicas+j] = a
	}
	return nil
}

func (l *loadRun) seed(t *testing.T) {
	t.Helper()
	l.agents = make([]*agent, l.Clusters*l.Replicas)
	g, ctx := errgroup.WithContext(t.Context())
	g.SetLimit(16)
	for i := range l.Clusters {
		g.Go(func() error { return l.register(ctx, i) })
	}
	require.NoError(t, g.Wait())
	cmd := exec.CommandContext(t.Context(), "docker", "exec", "-i", l.db, "psql", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres")
	layout := `'objects',json_build_array('ConfigMap/'||id||'/'||app)`
	if l.metrics != nil {
		layout = `'active',json_build_object('slot','blue','release','initial','uid','simulated','generation',1,'serviceHash',repeat('3',64)),
		'objects',json_build_array('Deployment/'||id||'/'||app||'-blue','Deployment/'||id||'/'||app||'-green',
		'Service/'||id||'/'||app,'Service/'||id||'/'||app||'-preview')`
	}
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`INSERT INTO gantry_installed(cluster_id,app,manifest)
	SELECT id,app,json_build_object('application',app,'revision','%s','repository','shipping/parcel','ref','refs/heads/main',
		'labels',json_build_object('environment','dev','cluster',id,'team','shipping'),
		'manifestHash',repeat('1',64),'inputHash',repeat('2',64),%s)::text
	FROM gantry_clusters CROSS JOIN (SELECT 'parcel-'||lpad(i::text,greatest(3,length(i::text)),'0') app FROM generate_series(0,%d) i) a;
	ANALYZE gantry_installed;
	SELECT count(*) FROM gantry_installed;`, l.commits[0], layout, l.Apps-1))
	n, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", n)
	require.Equal(t, strconv.Itoa(l.Apps*l.Clusters), strings.TrimSpace(string(n)))
}

func (l *loadRun) push(ctx context.Context, i int) (receipt, error) {
	body, err := json.Marshal(map[string]any{"before": l.commits[0], "after": l.commits[1], "ref": "refs/heads/main", "repository": map[string]string{"full_name": "shipping/parcel"}})
	if err != nil {
		return receipt{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+l.admin[i%l.Hubs]+"/api/v1/hooks/github/"+loadApp(i), bytes.NewReader(body))
	if err != nil {
		return receipt{}, err
	}
	req.Header.Set("X-Hub-Signature-256", "sha256="+signature([]byte(l.hooks[i]), body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	resp, err := l.api.Do(req)
	if err != nil {
		return receipt{}, err
	}
	defer closeResource(resp.Body)
	if resp.StatusCode != 200 {
		return receipt{}, fmt.Errorf("push HTTP %d", resp.StatusCode)
	}
	var r receipt
	err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&r)
	if err == nil && (len(r.Clusters) != l.Clusters || r.Duplicate || r.Release == "") {
		err = fmt.Errorf("incomplete push receipt")
	}
	for k, id := range r.Clusters {
		if id != loadID(k) {
			return receipt{}, fmt.Errorf("wrong target %s", id)
		}
	}
	return r, err
}

// These are cumulative PostgreSQL counters from this run's private database.
// Sample after the clock and release readback. Include setup and verification
// and never collect payloads, queries, tokens or individual identities.
type loadDatabase struct {
	RowsRead map[string]int64 `json:"sequentialRowsRead"`
	Phases   map[string]int   `json:"phaseEntries"`
	Jobs     map[string]int   `json:"jobs"`
}

func (l *loadRun) databaseStats(ctx context.Context) (*loadDatabase, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	const query = `SELECT json_build_object(
		'sequentialRowsRead',(SELECT json_object_agg(relname,seq_tup_read) FROM pg_stat_user_tables
			WHERE relname IN ('gantry_installed','gantry_pending','gantry_jobs','gantry_service_queues')),
		'phaseEntries',(SELECT json_object_agg(action_name,n) FROM (
			SELECT action_name,count(*) AS n FROM gantry_audit WHERE action_name LIKE 'rollout.%'
			GROUP BY action_name) AS a),
		'jobs',(SELECT json_object_agg(status,n) FROM (SELECT status,count(*) AS n FROM gantry_jobs GROUP BY status) AS j)
	)`
	out, err := exec.CommandContext(ctx, "docker", "exec", l.db, "psql", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-c", query).Output()
	if err != nil {
		return nil, err
	}
	var stats loadDatabase
	if err = json.Unmarshal(out, &stats); err != nil {
		return nil, err
	}
	return &stats, nil
}
