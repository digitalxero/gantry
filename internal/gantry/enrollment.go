package gantry

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"database/sql"
	"errors"
	"net/http"
	"time"

	clouddb "go.digitalxero.dev/cloud-db"
)

type certificateRequest struct {
	ConfirmCluster string `json:"confirmCluster"`
	Request        []byte `json:"request"`
}

type signedCertificate struct {
	Certificate string `json:"certificate"`
	CA          string `json:"ca"`
}

type enrollmentView struct {
	TrustDomain string `json:"trustDomain"`
	ID          string `json:"id"`
	IssuedAt    int64  `json:"issuedAt"`
	Expires     int64  `json:"expires"`
}

func (h *hub) enrollment(ctx context.Context, q clouddb.Querier, id string) (*enrollmentView, error) {
	view := &enrollmentView{TrustDomain: h.config.ControllerTLS.TrustDomain}
	err := q.QueryRowContext(ctx, "SELECT enrollment_id,issued_at,expires FROM gantry_enrollments WHERE cluster_id=$1", id).Scan(&view.ID, &view.IssuedAt, &view.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return view, nil
	}
	return view, err
}

func (h *hub) checkEnrollment(ctx context.Context, q clouddb.Querier, id string, r *http.Request) error {
	if !h.config.ControllerTLS.managed() {
		return nil
	}
	leaf := r.TLS.VerifiedChains[0][0]
	current, err := h.enrollment(ctx, q, id)
	if err != nil {
		return err
	}
	if current.ID == "" || current.ID != leaf.Subject.SerialNumber || !validNow(leaf, time.Now()) {
		return problem(401, "controller enrollment is no longer valid")
	}
	return nil
}

// Requests can span a revocation while reading the body or waiting for
// work. Check again in the transaction, including after each wake or retry.
func controllerTransaction[T any](h *hub, r *http.Request, id string, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	return controllerWrite(h, r, id, h.jobWrites, fn)
}

// The first lease check on a new offer uses the same capacity as a claim.
// Only periodic heartbeats and certificate renewal use the reserve. Choosing
// by URL would also admit the entire startup burst on the renewal endpoint.
func controllerWrite[T any](h *hub, r *http.Request, id string, slots chan struct{}, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	// A held receive never occupies a slot while it waits for a bell.
	// Bound admission ahead of database/sql, whose connection handoff
	// may otherwise starve individual requests in a fleet-wide burst.
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-r.Context().Done():
		var zero T
		return zero, r.Context().Err()
	}
	return transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (T, error) {
		if err := h.checkEnrollment(ctx, tx, id, r); err != nil {
			var zero T
			return zero, err
		}
		return fn(ctx, tx)
	})
}

func requestedKey(r *http.Request, id string) (*ecdsa.PublicKey, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, 16<<10)
	var input certificateRequest
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if input.ConfirmCluster != id || len(input.Request) == 0 || len(input.Request) > 4096 {
		return nil, problem(400, "confirm the cluster and supply a signed certificate request")
	}
	csr, err := x509.ParseCertificateRequest(input.Request)
	if err != nil || csr.Version != 0 || csr.CheckSignature() != nil || len(csr.Subject.Names) > 0 || len(csr.Extensions) > 0 {
		return nil, problem(400, "expected a valid signed request without requested names or extensions")
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, problem(400, "use a new ECDSA P-256 key for this identity")
	}
	return key, nil
}

func (h *hub) canEnroll(ctx context.Context, tx *sql.Tx, who identity, id string) error {
	if !h.allows(who, "enroll", id, "") || !h.allows(who, "view", id, "") {
		return problem(403, "controller enrollment denied")
	}
	all, err := h.inventory(ctx, tx, inventoryScope{cluster: id})
	if err != nil {
		return err
	}
	if !h.fullScope(who, "enroll", all[id]) {
		return problem(403, "enrollment requires access to every installed application")
	}
	return nil
}

func (h *hub) enrollController(r *http.Request, who identity) (any, error) {
	id := r.PathValue("id")
	if !h.allows(who, "enroll", id, "") || !h.allows(who, "view", id, "") {
		return nil, problem(403, "controller enrollment denied")
	}
	key, err := requestedKey(r, id)
	if err != nil {
		return nil, err
	}
	return transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (*signedCertificate, error) {
		if err := h.advance(ctx, tx); err != nil {
			return nil, err
		}
		if err := h.canEnroll(ctx, tx, who, id); err != nil {
			return nil, err
		}
		var previous string
		err := tx.QueryRowContext(ctx, "SELECT enrollment_id FROM gantry_enrollments WHERE cluster_id=$1", id).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if previous != "" {
			return nil, problem(409, "revoke the existing enrollment before replacing it")
		}
		enrollment := newID()
		if errors.Is(err, sql.ErrNoRows) {
			err = one(ctx, tx, "INSERT INTO gantry_enrollments(cluster_id,enrollment_id,issued_at,expires) VALUES($1,$2,0,0)", id, enrollment)
		} else {
			err = one(ctx, tx, "UPDATE gantry_enrollments SET enrollment_id=$1 WHERE cluster_id=$2 AND enrollment_id=''", enrollment, id)
		}
		if err != nil {
			return nil, err
		}
		return h.signController(ctx, tx, who.Actor, id, enrollment, "certificate.enrolled", key)
	})
}

func (h *hub) renewCertificate(r *http.Request, id string) (any, error) {
	key, err := requestedKey(r, id)
	if err != nil {
		return nil, err
	}
	leaf := r.TLS.VerifiedChains[0][0]
	return controllerWrite(h, r, id, h.leaseWrites, func(ctx context.Context, tx *sql.Tx) (*signedCertificate, error) {
		if key.Equal(leaf.PublicKey) {
			return nil, problem(400, "generate a fresh key for renewal")
		}
		if time.Now().Before(renewalTime(leaf)) {
			return nil, problem(409, "controller certificate is not due for renewal")
		}
		return h.signController(ctx, tx, "cluster:"+id, id, leaf.Subject.SerialNumber, "certificate.renewed", key)
	})
}

func (h *hub) signController(ctx context.Context, tx *sql.Tx, actor, id, enrollment, action string, key *ecdsa.PublicKey) (*signedCertificate, error) {
	a := h.credentials.issuer.Load()
	now, err := dbNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	issued := time.UnixMilli(now)
	if a == nil || !issued.Before(a.rotateAt) {
		return nil, problem(503, "certificate authority is rotating, retry shortly")
	}
	cert, err := a.issue(h.config.ControllerTLS, issued, key, id, enrollment)
	if err != nil {
		return nil, err
	}
	expires := issued.Add(h.config.ControllerTLS.Lifetime).Truncate(time.Second).UnixMilli()
	if err = one(ctx, tx, "UPDATE gantry_enrollments SET issued_at=$1,expires=$2 WHERE cluster_id=$3 AND enrollment_id=$4", now, expires, id, enrollment); err != nil {
		return nil, err
	}
	err = audit(ctx, tx, now, actor, action, id, "", "", map[string]any{"authority": a.generation, "expires": expires, "sha256": digest(cert)})
	if err != nil {
		return nil, err
	}
	return &signedCertificate{Certificate: string(cert), CA: string(a.bundle)}, nil
}

func (h *hub) revokeController(r *http.Request, who identity) (any, error) {
	id := r.PathValue("id")
	var input struct {
		ConfirmCluster string `json:"confirmCluster"`
		Enrollment     string `json:"enrollment"`
	}
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if input.ConfirmCluster != id || input.Enrollment == "" {
		return nil, problem(400, "confirm the cluster and current enrollment")
	}
	revoked, err := transact(r.Context(), h, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		if err := h.advance(ctx, tx); err != nil {
			return false, err
		}
		if err := h.canEnroll(ctx, tx, who, id); err != nil {
			return false, err
		}
		now, err := dbNow(ctx, tx)
		if err != nil {
			return false, err
		}
		if err = one(ctx, tx, "UPDATE gantry_enrollments SET enrollment_id='',issued_at=0,expires=0 WHERE cluster_id=$1 AND enrollment_id=$2", id, input.Enrollment); err != nil {
			return false, err
		}
		if err = one(ctx, tx, "UPDATE gantry_agents SET seen_at=0,candidates='{}' WHERE id=$1", id); err != nil {
			return false, err
		}
		// A replacement controller must produce a fresh upgrade preview.
		if err = one(ctx, tx, "UPDATE gantry_clusters SET generation=generation+1 WHERE id=$1", id); err != nil {
			return false, err
		}
		return true, audit(ctx, tx, now, who.Actor, "certificate.revoked", id, "", "", map[string]string{"enrollment": input.Enrollment})
	})
	if err == nil {
		h.bus.publish(id)
	}
	return revoked, err
}
