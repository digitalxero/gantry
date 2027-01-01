package gantry

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"gantry/internal/selector"
)

type request struct {
	Application string `json:"application"`
	Revision    string `json:"revision"`
	Selector    string `json:"selector"`
}
type destination struct {
	ID                string            `json:"id"`
	Labels            map[string]string `json:"labels"`
	Production        bool              `json:"production"`
	Generation        int64             `json:"generation"`
	ServiceGeneration int64             `json:"serviceGeneration"`
	Current           string            `json:"current"`
	next              int64
}

type review struct {
	Analysis *gateReview `json:"analysis,omitempty"`
	Strategy string      `json:"strategy,omitempty"`
	request
	Rules    map[string][]string `json:"rules"`
	ID       string              `json:"id"`
	Targets  []destination       `json:"targets"`
	Excluded map[string]string   `json:"excluded"`
	Expires  int64               `json:"expires"`
	Config   string              `json:"config"`
}
type receipt struct {
	Release   string   `json:"release"`
	Clusters  []string `json:"clusters"`
	Duplicate bool     `json:"duplicate"`
}

func (r review) ids() []string {
	var ids []string
	for _, t := range r.Targets {
		ids = append(ids, t.ID)
	}
	return ids
}

func (h *hub) resolve(ctx context.Context, tx *sql.Tx, u identity, input request, plan bool) (review, error) {
	res := review{request: input, Targets: []destination{}, Excluded: map[string]string{}, Config: h.config.hash}
	app := h.config.Applications[input.Application]
	if plan && (app == nil || !revisionOK(input.Revision)) {
		return res, problem(400, "choose an application and full 40-character Git commit SHA")
	}
	// A preview names the rollout policy, so it needs the same grant as the
	// fleet view. Answer exactly as for an unknown name, or the difference
	// would list the configured applications to anyone who can sign in.
	hook := strings.HasPrefix(u.Actor, "hook:")
	known := app != nil && (plan || hook || slices.ContainsFunc(sortedKeys(h.config.Clusters), func(id string) bool {
		return h.allows(u, "view", id, input.Application)
	}))
	if input.Application != "" && !known {
		return res, problem(400, "invalid application")
	}
	query, err := selector.New().WithYAML([]byte(input.Selector)).Build()
	if err != nil {
		return res, problem(400, err.Error())
	}
	res.Rules = query.Requirements()
	if app != nil {
		res.Strategy = app.Rollout.strategy()
		res.Analysis = app.Rollout.review()
	}
	all, err := h.inventory(ctx, tx, inventoryScope{targetsOnly: true, application: input.Application})
	if err != nil {
		return res, err
	}
	for _, id := range sortedKeys(all) {
		c := all[id]
		visible := h.allows(u, "view", id, input.Application)
		eligible := app == nil || app.query.Matches(c.Labels)
		if !eligible || !query.Matches(c.Labels) {
			if visible {
				if !eligible {
					res.Excluded[id] = "outside application selector"
				} else {
					res.Excluded[id] = "labels do not match"
				}
			}
			continue
		}
		if plan && (!visible && !hook || !h.allows(u, "deploy", id, input.Application)) {
			return res, problem(403, "one or more targets are outside your deployment scope")
		}
		if hook && c.Production {
			return res, problem(403, "production requires a reviewed plan")
		}
		if visible || hook {
			res.Targets = append(res.Targets, destination{id, c.Labels, c.Production, c.Generation, c.serviceGeneration, c.Installed[input.Application].Revision, c.Queued + 1})
		}
	}
	if plan && len(res.Targets) == 0 {
		return res, problem(409, "selector matches no eligible clusters")
	}
	return res, nil
}

func (h *hub) targets(r *http.Request, u identity) (any, error) {
	var input request
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	return readSnapshot(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (review, error) { return h.resolve(ctx, tx, u, input, false) })
}

func (h *hub) plan(r *http.Request, u identity) (any, error) {
	var input request
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	return transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (review, error) {
		p, err := h.resolve(ctx, tx, u, input, true)
		if err != nil {
			return p, err
		}
		now, err := dbNow(ctx, tx)
		if err != nil {
			return p, err
		}
		p.ID, p.Expires = newID(), now+600000
		data, err := json.Marshal(p)
		if err != nil {
			return p, err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO gantry_plans(id,actor,body,expires,approved_at) VALUES($1,$2,$3,$4,0)", p.ID, u.Actor, string(data), p.Expires)
		return p, err
	})
}

func (h *hub) approve(r *http.Request, u identity) (any, error) {
	var input struct {
		ConfirmProduction bool `json:"confirmProduction"`
	}
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	result, err := transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (receipt, error) {
		// Concurrent approvals on different hub replicas must see the same
		// receipt, including under PostgreSQL's default read committed mode.
		if err := h.advance(ctx, tx); err != nil {
			return receipt{}, err
		}
		var raw string
		var approved int64
		now, err := dbNow(ctx, tx)
		if err != nil {
			return receipt{}, err
		}
		err = tx.QueryRowContext(ctx, "SELECT body,approved_at FROM gantry_plans WHERE id=$1 AND actor=$2 AND expires>$3", id, u.Actor, now).Scan(&raw, &approved)
		if errors.Is(err, sql.ErrNoRows) {
			return receipt{}, problem(404, "review expired or unavailable")
		}
		if err != nil {
			return receipt{}, err
		}
		var p review
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return receipt{}, err
		}
		if p.Config != h.config.hash {
			return receipt{}, problem(409, "configuration changed, review again")
		}
		if approved != 0 {
			return receipt{id, p.ids(), true}, nil
		}
		fresh, err := h.resolve(ctx, tx, u, p.request, true)
		if err != nil {
			return receipt{}, err
		}
		if !slices.EqualFunc(fresh.Targets, p.Targets, func(a, b destination) bool {
			return a.ID == b.ID && a.Generation == b.Generation && a.ServiceGeneration == b.ServiceGeneration && a.Current == b.Current && a.Production == b.Production
		}) {
			return receipt{}, problem(409, "destinations changed, review again")
		}
		if !input.ConfirmProduction && slices.ContainsFunc(p.Targets, func(t destination) bool { return t.Production }) {
			return receipt{}, problem(409, "confirm production before approving")
		}
		if err = one(ctx, tx, "UPDATE gantry_plans SET approved_at=$1 WHERE id=$2 AND approved_at=0", now, id); err != nil {
			return receipt{}, err
		}
		p.Targets = fresh.Targets
		return h.sendRelease(ctx, tx, now, u, p)
	})
	return h.afterCommit(result, err)
}

func (h *hub) sendRelease(ctx context.Context, tx *sql.Tx, now int64, u identity, p review) (receipt, error) {
	app := h.config.Applications[p.Application]
	var batch []queuedDeployment
	for _, t := range p.Targets {
		payload := work{ticket: ticket{Seq: t.next}, Kind: "deploy", Rollout: app.Rollout, Release: p.ID, Revision: p.Revision, Application: p.Application,
			Push:    strings.HasPrefix(u.Actor, "hook:"),
			Install: &installation{Application: p.Application, Repository: app.Repository, Ref: app.Ref, Revision: p.Revision, Labels: t.Labels}}
		details := map[string]any{"selector": p.Selector, "revision": p.Revision, "previous": t.Current, "production": t.Production}
		if h.db.Backend() == "postgres" && len(p.Targets) > 1 {
			payload.Cluster = t.ID
			raw, err := marshalWork(payload)
			if err != nil {
				return receipt{}, err
			}
			info, err := json.Marshal(details)
			if err != nil {
				return receipt{}, err
			}
			batch = append(batch, queuedDeployment{t.ID, t.Generation, t.ServiceGeneration, t.next, string(raw), eventID(now), string(info)})
			if len(batch) == 128 {
				if err = enqueueBatch(ctx, tx, now, u.Actor, p, batch); err != nil {
					return receipt{}, err
				}
				batch = batch[:0]
			}
			continue
		}
		if err := enqueue(ctx, tx, now, t.ID, t.Generation, t.ServiceGeneration, payload); err != nil {
			return receipt{}, err
		}
		if err := audit(ctx, tx, now, u.Actor, "deploy.queued", t.ID, p.Application, p.ID, details); err != nil {
			return receipt{}, err
		}
	}
	if len(batch) > 0 {
		if err := enqueueBatch(ctx, tx, now, u.Actor, p, batch); err != nil {
			return receipt{}, err
		}
	}
	return receipt{p.ID, p.ids(), false}, nil
}

func (h *hub) afterCommit(result receipt, err error) (receipt, error) {
	if err == nil && !result.Duplicate {
		h.bus.publish(result.Clusters...)
	}
	return result, err
}

type push struct {
	Before     string `json:"before"`
	After      string `json:"after"`
	Ref        string `json:"ref"`
	Forced     bool   `json:"forced"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

func (h *hub) github(_ http.ResponseWriter, r *http.Request) (any, error) {
	name := r.PathValue("app")
	app := h.config.Applications[name]
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, problem(400, "invalid payload or size")
	}
	if app == nil || app.secret == "" || !hmac.Equal([]byte("sha256="+signature([]byte(app.secret), raw)), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		return nil, problem(401, "invalid webhook signature")
	}
	if r.Header.Get("X-GitHub-Event") == "ping" {
		return map[string]bool{"ok": true}, nil
	}
	var event push
	if r.Header.Get("X-GitHub-Event") != "push" || json.Unmarshal(raw, &event) != nil ||
		event.Repository.FullName != app.Repository || event.Ref != app.Ref || event.Deleted || event.Forced ||
		!revisionOK(event.After) || !sha.MatchString(event.Before) || event.Before == event.After {
		return nil, problem(400, "expected a matching, non-forced branch push")
	}
	filters, err := json.Marshal(map[string]any{"selector": app.query.Requirements()})
	if err != nil {
		return nil, err
	}
	// A burst of signed pushes contends for the same configuration epoch.
	// Bound its use of the connection pool so lease traffic can keep flowing.
	select {
	case h.pushSlots <- struct{}{}:
		defer func() { <-h.pushSlots }()
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	u := identity{Actor: "hook:" + name}
	result, err := transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (receipt, error) {
		if err := h.advance(ctx, tx); err != nil {
			return receipt{}, err
		}
		var release, targets string
		err := tx.QueryRowContext(ctx, "SELECT release_id,targets FROM gantry_pushes WHERE app=$1 AND revision=$2", name, event.After).Scan(&release, &targets)
		if err == nil {
			prior := receipt{Release: release, Duplicate: true}
			err = json.Unmarshal([]byte(targets), &prior.Clusters)
			return prior, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return receipt{}, err
		}
		var previous string
		err = tx.QueryRowContext(ctx, "SELECT revision FROM gantry_heads WHERE app=$1", name).Scan(&previous)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, "INSERT INTO gantry_heads(app,revision) VALUES($1,$2)", name, event.After)
		case err != nil:
			return receipt{}, err
		case previous != event.Before:
			return receipt{}, problem(409, "push out of sequence, redeliver the missing event")
		default:
			err = one(ctx, tx, "UPDATE gantry_heads SET revision=$1 WHERE app=$2 AND revision=$3", event.After, name, previous)
		}
		if err != nil {
			return receipt{}, err
		}
		p, err := h.resolve(ctx, tx, u, request{Application: name, Revision: event.After, Selector: string(filters)}, true)
		if err != nil {
			return receipt{}, err
		}
		p.ID = newID()
		now, err := dbNow(ctx, tx)
		if err != nil {
			return receipt{}, err
		}
		data, err := json.Marshal(p.ids())
		if err != nil {
			return receipt{}, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO gantry_pushes(app,revision,release_id,targets) VALUES($1,$2,$3,$4)", name, event.After, p.ID, string(data)); err != nil {
			return receipt{}, err
		}
		return h.sendRelease(ctx, tx, now, u, p)
	})
	return h.afterCommit(result, err)
}

type queuedDeployment struct {
	ID                string `json:"id"`
	Generation        int64  `json:"generation"`
	ServiceGeneration int64  `json:"service_generation"`
	Seq               int64  `json:"seq"`
	Payload           string `json:"payload"`
	Event             string `json:"event_id"`
	Details           string `json:"details"`
}

// PostgreSQL supports data-modifying CTEs. Send bounded groups in the
// existing approval transaction, fencing each reviewed generation and queue
// head. Any mismatch aborts the entire release, including prior groups.
func enqueueBatch(ctx context.Context, tx *sql.Tx, now int64, actor string, p review, items []queuedDeployment) error {
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `WITH targets AS (
		SELECT * FROM json_to_recordset($1::json)
			AS t(id text,generation bigint,service_generation bigint,seq bigint,payload text,event_id text,details text)
	), advanced AS (
		UPDATE gantry_clusters c SET queued=t.seq
		FROM targets t WHERE c.id=t.id AND ($7::boolean OR c.generation=t.generation) AND c.queued=t.seq-1
		RETURNING c.id
	), scheduled AS (
		INSERT INTO gantry_service_queues AS q(cluster_id,app,head_seq,tail_seq,generation)
		SELECT id,$3,seq,seq,1 FROM targets JOIN advanced USING(id)
		ON CONFLICT(cluster_id,app) DO UPDATE SET
			head_seq=CASE WHEN q.head_seq=0 THEN EXCLUDED.head_seq ELSE q.head_seq END,
			tail_seq=EXCLUDED.tail_seq,generation=q.generation+1
		WHERE q.tail_seq<EXCLUDED.tail_seq AND ($7::boolean OR
			q.generation=(SELECT service_generation FROM targets WHERE id=q.cluster_id))
		RETURNING cluster_id
	), ready AS (
		SELECT t.* FROM targets t JOIN scheduled s ON t.id=s.cluster_id
	), jobs AS (
		INSERT INTO gantry_jobs(cluster_id,seq,release_id,kind,app,revision,payload,status,attempts,lease,expires,result_body,created,finished)
		SELECT id,seq,$2,'deploy',$3,$4,payload,'queued',0,'',0,'null',$5,0 FROM ready
	), ledger AS (
		INSERT INTO gantry_delivery(release_id,cluster_id,seq,first_claim,updated,progress)
		SELECT $2,id,seq,0,$5,'null' FROM ready
	)
	INSERT INTO gantry_audit(cluster_id,event_id,created,actor,action_name,app,release_id,details)
	SELECT id,event_id,$5,$6,'deploy.queued',$3,$2,details FROM ready`, string(data), p.ID, p.Application, p.Revision, now, actor, strings.HasPrefix(actor, "hook:"))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != int64(len(items)) {
		return problem(409, "destinations changed, review again")
	}
	return err
}
