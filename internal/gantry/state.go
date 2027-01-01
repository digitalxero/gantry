package gantry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"gantry/internal/selector"
	clouddb "go.digitalxero.dev/cloud-db"
	"k8s.io/apimachinery/pkg/util/validation"
)

func sortedKeys[V any](values map[string]V) []string { return slices.Sorted(maps.Keys(values)) }

type installation struct {
	Active       *slotIdentity     `json:"active,omitempty"`
	Application  string            `json:"application"`
	Revision     string            `json:"revision"`
	Repository   string            `json:"repository"`
	Ref          string            `json:"ref"`
	Labels       map[string]string `json:"labels"`
	ManifestHash string            `json:"manifestHash,omitempty"`
	InputHash    string            `json:"inputHash,omitempty"`
	Objects      []string          `json:"objects,omitempty"`
}

type clusterState struct {
	ID                string                  `json:"id"`
	Group             string                  `json:"group"`
	Production        bool                    `json:"production"`
	Labels            map[string]string       `json:"labels"`
	LabelVersion      int64                   `json:"labelVersion"`
	Generation        int64                   `json:"generation"`
	Version           string                  `json:"version"`
	Candidates        map[string]*candidate   `json:"candidates"`
	UpdateVersion     string                  `json:"updateVersion,omitempty"`
	SeenAt            int64                   `json:"seenAt"`
	Queued            int64                   `json:"queued"`
	Completed         int64                   `json:"completed"`
	Installed         map[string]installation `json:"installed"`
	Incomplete        []string                `json:"incomplete"`
	Actions           []string                `json:"actions"`
	Enrollment        *enrollmentView         `json:"enrollment,omitempty"`
	Applications      map[string][]string     `json:"applications"`
	edits             map[string]string
	serviceGeneration int64
}

func (h *hub) labelsFor(id string, edits map[string]string) (map[string]string, error) {
	raw := map[string]string{}
	maps.Copy(raw, h.config.Clusters[id].Labels)
	for k, v := range edits {
		if v == "" {
			delete(raw, k)
		} else {
			raw[k] = v
		}
	}
	return selector.Labels(id, raw, h.config.ProjectSuffixes)
}

// Delivery only needs one application's baseline, and a controller operation
// only needs one destination. Never materialize unrelated installations.
type inventoryScope struct {
	cluster     string
	application string
	targetsOnly bool
}

func (h *hub) inventory(ctx context.Context, tx *sql.Tx, scope inventoryScope) (map[string]*clusterState, error) {
	query := `SELECT c.id,c.edits,c.label_version,c.generation,c.queued,c.completed,a.agent_version,a.candidates,a.seen_at
		FROM gantry_clusters c JOIN gantry_agents a ON c.id=a.id`
	var args []any
	expected := len(h.config.Clusters)
	if scope.cluster != "" {
		query += " WHERE c.id=$1"
		args = []any{scope.cluster}
		expected = 1
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	out := map[string]*clusterState{}
	for rows.Next() {
		var edits, candidates string
		c := &clusterState{Installed: map[string]installation{}, Applications: map[string][]string{}, Actions: []string{}, Incomplete: []string{}}
		if err = rows.Scan(&c.ID, &edits, &c.LabelVersion, &c.Generation, &c.Queued, &c.Completed, &c.Version, &candidates, &c.SeenAt); err != nil {
			return nil, err
		}
		cfg := h.config.Clusters[c.ID]
		if cfg == nil {
			continue
		}
		c.Group, c.Production = cfg.Group, *cfg.Production
		if err = json.Unmarshal([]byte(edits), &c.edits); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(candidates), &c.Candidates); err != nil {
			return nil, err
		}
		if c.Labels, err = h.labelsFor(c.ID, c.edits); err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != expected {
		return nil, errors.New("incomplete cluster inventory")
	}
	if scope.targetsOnly && scope.application == "" {
		return out, nil
	}
	if scope.targetsOnly && scope.application != "" {
		queues, e := tx.QueryContext(ctx, "SELECT cluster_id,generation FROM gantry_service_queues WHERE app=$1", scope.application)
		if e != nil {
			return nil, e
		}
		defer closeRows(queues)
		for queues.Next() {
			var id string
			var generation int64
			if e = queues.Scan(&id, &generation); e != nil {
				return nil, e
			}
			if c := out[id]; c != nil {
				c.serviceGeneration = generation
			}
		}
		if e = queues.Err(); e != nil {
			return nil, e
		}
	}
	query = "SELECT cluster_id,app,manifest FROM gantry_installed"
	if scope.cluster != "" {
		query += " WHERE cluster_id=$1"
	} else if scope.targetsOnly {
		query += " WHERE app=$1"
		args = []any{scope.application}
	}
	rows, err = tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	for rows.Next() {
		var id, app, raw string
		if err = rows.Scan(&id, &app, &raw); err != nil {
			return nil, err
		}
		if c := out[id]; c != nil {
			var item installation
			if err = json.Unmarshal([]byte(raw), &item); err != nil {
				return nil, err
			}
			c.Installed[app] = item
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if scope.targetsOnly {
		return out, nil
	}
	query = "SELECT cluster_id,app FROM gantry_pending"
	if scope.cluster != "" {
		query += " WHERE cluster_id=$1"
	}
	rows, err = tx.QueryContext(ctx, query+" ORDER BY cluster_id,app", args...)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	for rows.Next() {
		var id, app string
		if err = rows.Scan(&id, &app); err != nil {
			return nil, err
		}
		if c := out[id]; c != nil {
			c.Incomplete = append(c.Incomplete, app)
		}
	}
	return out, rows.Err()
}

func readSnapshot[T any](ctx context.Context, h *hub, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	ctx = clouddb.WithForceWriter(ctx)
	if h.db.Backend() == "postgres" {
		ctx = clouddb.WithIsolation(ctx, sql.LevelRepeatableRead)
	}
	return clouddb.ReadTxValue(ctx, h.db, func(ctx context.Context, tx *sql.Tx) (T, error) {
		var zero T
		if err := h.active(ctx, tx); err != nil {
			return zero, err
		}
		return fn(ctx, tx)
	})
}

type applicationView struct {
	Strategy   string              `json:"strategy,omitempty"`
	Repository string              `json:"repository"`
	Ref        string              `json:"ref"`
	Selector   map[string][]string `json:"selector"`
	Push       bool                `json:"push"`
}
type fleetView struct {
	Config       string                     `json:"config"`
	User         identity                   `json:"user"`
	Clusters     []*clusterState            `json:"clusters"`
	Applications map[string]applicationView `json:"applications"`
	Jobs         []jobView                  `json:"jobs"`
	Audit        []eventView                `json:"audit"`
	Time         int64                      `json:"time"`
}
type jobView struct {
	Cluster     string          `json:"cluster"`
	Seq         int64           `json:"seq"`
	Release     string          `json:"release"`
	Kind        string          `json:"kind"`
	Application string          `json:"application"`
	Revision    string          `json:"revision"`
	Status      string          `json:"status"`
	Attempts    int64           `json:"attempts"`
	Result      json.RawMessage `json:"result"`
	Created     int64           `json:"created"`
	Finished    int64           `json:"finished"`
}
type eventView struct {
	// Stable across polls, so a client can keep one entry open while
	// newer events arrive above it.
	ID          string          `json:"id"`
	Cluster     string          `json:"cluster"`
	Actor       string          `json:"actor"`
	Action      string          `json:"action"`
	Application string          `json:"application"`
	Release     string          `json:"release"`
	Details     json.RawMessage `json:"details"`
	Created     int64           `json:"created"`
}

func (h *hub) fleet(r *http.Request, who identity) (any, error) {
	return readSnapshot(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (*fleetView, error) {
		all, err := h.inventory(ctx, tx, inventoryScope{})
		if err != nil {
			return nil, err
		}
		v := &fleetView{User: who, Config: h.config.hash, Clusters: []*clusterState{}, Applications: map[string]applicationView{}, Jobs: []jobView{}, Audit: []eventView{}}
		v.Time, err = dbNow(ctx, tx)
		if err != nil {
			return nil, err
		}
		for _, id := range sortedKeys(all) {
			if !h.allows(who, "view", id, "") {
				continue
			}
			c := all[id]
			allApps := true
			c.Incomplete = slices.DeleteFunc(c.Incomplete, func(name string) bool {
				if !h.allows(who, "view", id, name) {
					allApps = false
					return true
				}
				return false
			})
			for name := range c.Installed {
				if !h.allows(who, "view", id, name) {
					delete(c.Installed, name)
					allApps = false
				}
			}
			for name, a := range h.config.Applications {
				if !h.allows(who, "view", id, name) {
					continue
				}
				v.Applications[name] = applicationView{a.Rollout.strategy(), a.Repository, a.Ref, a.query.Requirements(), a.WebhookSecretEnv != ""}
				c.Applications[name] = []string{"view"}
				if a.query.Matches(c.Labels) && h.allows(who, "deploy", id, name) {
					c.Applications[name] = append(c.Applications[name], "deploy")
				}
			}
			for _, action := range []string{"labels", "preview", "upgrade"} {
				if action == "labels" && h.allows(who, action, id, "") || action != "labels" && allApps && h.fullScope(who, action, c) {
					c.Actions = append(c.Actions, action)
				}
			}
			if !slices.Contains(c.Actions, "preview") && !slices.Contains(c.Actions, "upgrade") {
				c.Candidates = nil
			}
			c.UpdateVersion = controllerUpdate(c.Version, c.Candidates)
			if h.config.ControllerTLS.managed() && allApps && h.fullScope(who, "enroll", c) {
				c.Actions = append(c.Actions, "enroll")
				c.Enrollment, err = h.enrollment(ctx, tx, id)
				if err != nil {
					return nil, err
				}
			}
			v.Clusters = append(v.Clusters, c)
			if err = h.history(ctx, tx, who, v, c); err != nil {
				return nil, err
			}
		}
		if len(v.Clusters) == 0 {
			return nil, problem(403, "no visible clusters")
		}
		if h.canUpgradeHub(who) {
			if err = h.auditHistory(ctx, tx, who, v, nil); err != nil {
				return nil, err
			}
		}
		slices.SortStableFunc(v.Jobs, func(a, b jobView) int { return int(b.Created - a.Created) })
		slices.SortStableFunc(v.Audit, func(a, b eventView) int { return int(b.Created - a.Created) })
		return v, nil
	})
}

func (h *hub) history(ctx context.Context, tx *sql.Tx, who identity, v *fleetView, c *clusterState) error {
	// Keep a 50-service burst visible, even when newer jobs push an
	// in-flight head out of recent history. Restrict both branches to
	// primary-key ranges or the small set of durable queue heads.
	const jobs = `SELECT seq,release_id,kind,app,revision,status,attempts,result_body,created,finished
		FROM gantry_jobs WHERE cluster_id=$1 AND `
	cutoff := max(int64(0), c.Queued-50)
	query := jobs + "seq>$2"
	if cutoff > 0 && c.Queued != c.Completed {
		query += " UNION ALL " + jobs + `seq<=$2 AND seq IN (
			SELECT head_seq FROM gantry_service_queues WHERE cluster_id=$1 AND head_seq>0)`
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY seq DESC", c.ID, cutoff)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	for rows.Next() {
		j := jobView{Cluster: c.ID}
		var result string
		if err = rows.Scan(&j.Seq, &j.Release, &j.Kind, &j.Application, &j.Revision, &j.Status, &j.Attempts, &result, &j.Created, &j.Finished); err != nil {
			return err
		}
		if !h.allows(who, "view", c.ID, j.Application) {
			continue
		}
		if j.Kind != "deploy" && c.Candidates == nil {
			continue
		}
		j.Result = json.RawMessage(result)
		v.Jobs = append(v.Jobs, j)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return h.auditHistory(ctx, tx, who, v, c)
}

// The empty cluster ID is reserved for management actions. It is never
// included in the per-cluster audit trail of a delegated operator.
func (h *hub) auditHistory(ctx context.Context, tx *sql.Tx, who identity, v *fleetView, c *clusterState) error {
	id := ""
	if c != nil {
		id = c.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT event_id,actor,action_name,app,release_id,details,created FROM gantry_audit
		WHERE cluster_id=$1 ORDER BY event_id DESC LIMIT 40`, id)
	if err != nil {
		return err
	}
	defer closeRows(rows)
	for rows.Next() {
		e := eventView{Cluster: id}
		var details string
		if err = rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Application, &e.Release, &details, &e.Created); err != nil {
			return err
		}
		if c == nil {
			if !strings.HasPrefix(e.Action, "hub.upgrade.") {
				continue
			}
		} else if strings.HasPrefix(e.Action, "certificate.") {
			if c.Enrollment == nil {
				continue
			}
		} else if !h.allows(who, "view", c.ID, e.Application) || e.Application == "" && e.Action != "labels.updated" && c.Candidates == nil {
			continue
		}
		e.Details = json.RawMessage(details)
		v.Audit = append(v.Audit, e)
	}
	return rows.Err()
}

func (h *hub) editLabels(r *http.Request, who identity) (any, error) {
	id := r.PathValue("id")
	if !h.allows(who, "view", id, "") || !h.allows(who, "labels", id, "") {
		return nil, problem(403, "label change denied")
	}
	var input struct {
		LabelVersion *int64             `json:"labelVersion"`
		Changes      map[string]*string `json:"changes"`
	}
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if input.LabelVersion == nil || len(input.Changes) == 0 {
		return nil, problem(400, "supply labelVersion and label changes")
	}
	return transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
		if err := h.advance(ctx, tx); err != nil {
			return nil, err
		}
		all, err := h.inventory(ctx, tx, inventoryScope{cluster: id})
		if err != nil {
			return nil, err
		}
		c := all[id]
		if c.LabelVersion != *input.LabelVersion {
			return nil, problem(409, "labels changed since review, reopen the editor")
		}
		for key, value := range input.Changes {
			if key == "cluster" || len(validation.IsQualifiedName(key)) != 0 {
				return nil, problem(400, "invalid or reserved label key")
			}
			if value == nil {
				c.edits[key] = ""
			} else if *value != "" {
				c.edits[key] = *value
			} else {
				return nil, problem(400, "use null to remove a label")
			}
		}
		labels, err := h.labelsFor(id, c.edits)
		if err != nil {
			return nil, problem(400, err.Error())
		}
		data, err := json.Marshal(c.edits)
		if err != nil {
			return nil, err
		}
		if len(data) > 16384 {
			return nil, problem(400, "too many label edits")
		}
		err = one(ctx, tx, "UPDATE gantry_clusters SET edits=$1,label_version=label_version+1,generation=generation+1 WHERE id=$2 AND label_version=$3", string(data), id, c.LabelVersion)
		if err != nil {
			return nil, err
		}
		now, err := dbNow(ctx, tx)
		if err != nil {
			return nil, err
		}
		return labels, audit(ctx, tx, now, who.Actor, "labels.updated", id, "", "", map[string]any{"before": c.Labels, "after": labels})
	})
}
