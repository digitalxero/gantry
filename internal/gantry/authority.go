package gantry

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"time"
)

// Every leaf receives the current and next trust anchors. The next key is
// promoted only after a full term. An old public root outlives all the leaves
// it issued, but the signing key is discarded at promotion.
const (
	authorityTerm    = 180 * 24 * time.Hour
	authorityOverlap = 14 * 24 * time.Hour
	clockAllowance   = 30 * time.Second
)

var errAuthority = errors.New("cannot open the fleet authority, check the original CA encryption key, trust domain and database backup")

// This structure is persisted only as a single authenticated ciphertext.
type signingPair struct {
	Certificate []byte `json:"certificate"`
	Key         []byte `json:"key"`
}

type authorityRecord struct {
	Current  signingPair `json:"current"`
	Next     signingPair `json:"next"`
	Previous []byte      `json:"previous,omitempty"`
	RotateAt time.Time   `json:"rotateAt"`
}

// A replica publishes a complete immutable snapshot after the transaction
// commits. The server key belongs only to this replica.
type fleetAuthority struct {
	generation int64
	sealed     string
	rotateAt   time.Time
	parent     *x509.Certificate
	key        *ecdsa.PrivateKey
	bundle     []byte
	server     *tlsMaterial
}

func generateAuthority(now, until time.Time) (signingPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return signingPair{}, err
	}
	template := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "Gantry fleet CA " + newID()},
		NotBefore: now.Add(-clockAllowance), NotAfter: until,
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		MaxPathLenZero: true,
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return signingPair{}, err
	}
	raw, err := x509.MarshalECPrivateKey(key)
	return signingPair{Certificate: cert, Key: raw}, err
}

func (r *authorityRecord) rotate(now time.Time) error {
	activeAt := now.Add(authorityTerm)
	newKey, err := generateAuthority(now, activeAt.Add(authorityTerm+authorityOverlap))
	if err != nil {
		return err
	}
	if r.RotateAt.IsZero() || !now.Before(r.RotateAt.Add(authorityTerm)) {
		// Initial creation, or an offline interval exceeding the lifetimes of
		// every previously issued leaf. Recovery then needs fresh enrollment.
		r.Current, err = generateAuthority(now, activeAt.Add(authorityOverlap))
		if err != nil {
			return err
		}
		r.Previous = nil
	} else {
		r.Previous = r.Current.Certificate
		r.Current = r.Next
		// Keep the cutover aligned with the pre-announced root's validity.
		activeAt = r.RotateAt.Add(authorityTerm)
	}
	r.Next = newKey
	r.RotateAt = activeAt
	return nil
}

func authorityCipher(cfg *hubConfig, generation int64) (cipher.AEAD, []byte, error) {
	block, err := aes.NewCipher(cfg.caKey)
	if err != nil {
		return nil, nil, errAuthority
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, nil, errAuthority
	}
	aad := fmt.Appendf(nil, "gantry/authority/v1/%s/%d", cfg.ControllerTLS.TrustDomain, generation)
	return aead, aad, nil
}

func sealAuthority(cfg *hubConfig, generation int64, r *authorityRecord) (string, error) {
	aead, aad, err := authorityCipher(cfg, generation)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	defer clear(plain)
	return base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, plain, aad)), nil
}

func openAuthority(cfg *hubConfig, generation int64, sealed string) (authorityRecord, error) {
	var record authorityRecord
	aead, aad, err := authorityCipher(cfg, generation)
	if err != nil {
		return record, err
	}
	data, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || generation < 1 {
		return record, errAuthority
	}
	plain, err := aead.Open(nil, nil, data, aad)
	if err != nil {
		return record, errAuthority
	}
	defer clear(plain)
	if json.Unmarshal(plain, &record) != nil || record.RotateAt.IsZero() || len(record.Current.Key) == 0 || len(record.Next.Key) == 0 {
		return authorityRecord{}, errAuthority
	}
	return record, nil
}

func certPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (s *signingPair) signingKey() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, err := x509.ParseCertificate(s.Certificate)
	if err != nil || !cert.IsCA || !cert.MaxPathLenZero || cert.CheckSignatureFrom(cert) != nil {
		return nil, nil, errAuthority
	}
	key, err := x509.ParseECPrivateKey(s.Key)
	if err != nil || !key.PublicKey.Equal(cert.PublicKey) {
		return nil, nil, errAuthority
	}
	return cert, key, nil
}

func (r *authorityRecord) activate(cfg controllerTLSConfig, generation int64, sealed string, now time.Time) (*fleetAuthority, error) {
	current, key, err := r.Current.signingKey()
	if err != nil || !validNow(current, now) || current.NotAfter.Before(r.RotateAt.Add(7*24*time.Hour)) {
		return nil, errAuthority
	}
	next, _, err := r.Next.signingKey()
	if err != nil || !validNow(next, now) || next.Equal(current) || next.NotAfter.Before(r.RotateAt.Add(authorityTerm+7*24*time.Hour)) {
		return nil, errAuthority
	}
	a := &fleetAuthority{generation: generation, sealed: sealed, rotateAt: r.RotateAt, parent: current, key: key}
	a.bundle = append(certPEM(current.Raw), certPEM(next.Raw)...)
	if len(r.Previous) > 0 {
		previous, err := x509.ParseCertificate(r.Previous)
		if err != nil || !previous.IsCA || previous.CheckSignatureFrom(previous) != nil {
			return nil, errAuthority
		}
		if validNow(previous, now) {
			a.bundle = append(a.bundle, certPEM(previous.Raw)...)
		}
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serverCert, err := a.issue(cfg, now, &serverKey.PublicKey, "", "")
	if err != nil {
		return nil, err
	}
	private, err := privatePEM(serverKey)
	if err != nil {
		return nil, err
	}
	a.server, err = (&controllerCredentials{files: cfg}).parse(serverCert, private, a.bundle)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func privatePEM(key *ecdsa.PrivateKey) ([]byte, error) {
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), nil
}

// Only a verified public key comes from the requester. Names, usages, validity,
// serial numbers and CA constraints always come from Gantry.
func (a *fleetAuthority) issue(cfg controllerTLSConfig, now time.Time, public *ecdsa.PublicKey, cluster, enrollment string) ([]byte, error) {
	leaf := &x509.Certificate{
		NotBefore: now.Add(-clockAllowance), NotAfter: now.Add(cfg.Lifetime),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	if !validNow(a.parent, now) || leaf.NotAfter.After(a.parent.NotAfter) {
		return nil, errAuthority
	}
	if cluster == "" {
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		if ip := net.ParseIP(cfg.ServerName); ip != nil {
			leaf.IPAddresses = []net.IP{ip}
		} else {
			leaf.DNSNames = []string{cfg.ServerName}
		}
	} else {
		if !nameOK(cluster) || enrollment == "" {
			return nil, errAuthority
		}
		leaf.Subject.SerialNumber = enrollment
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		leaf.URIs = []*url.URL{{Scheme: "spiffe", Host: cfg.TrustDomain, Path: "/gantry/controller/" + cluster}}
	}
	raw, err := x509.CreateCertificate(rand.Reader, leaf, a.parent, public, a.key)
	if err != nil {
		return nil, err
	}
	return certPEM(raw), nil
}

func renewalTime(cert *x509.Certificate) time.Time {
	return cert.NotAfter.Add(-cert.NotAfter.Sub(cert.NotBefore) / 3)
}

// Called inside the same transaction that checks the fleet configuration.
// Concurrent first starts race on the primary key. A rollover uses a guarded
// update so no replica can replace another winner with its own next root.
func (h *hub) loadAuthority(ctx context.Context, tx *sql.Tx, initial bool) (*fleetAuthority, error) {
	var generation int64
	var sealed string
	err := tx.QueryRowContext(ctx, "SELECT generation,sealed FROM gantry_authority WHERE id='fleet'").Scan(&generation, &sealed)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return nil, err
	}
	if missing {
		if !initial {
			return nil, errAuthority
		}
		var enrolled int64
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM gantry_enrollments").Scan(&enrolled); err != nil {
			return nil, err
		}
		if enrolled > 0 {
			return nil, errAuthority
		}
	}
	millis, err := dbNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := time.UnixMilli(millis).UTC()
	cached := h.credentials.issuer.Load()
	if cached != nil && cached.generation == generation && cached.sealed == sealed && now.Before(cached.rotateAt) && now.Before(renewalTime(cached.server.keyPair.Leaf)) {
		return cached, nil
	}
	var record authorityRecord
	if !missing {
		record, err = openAuthority(h.config, generation, sealed)
		if err != nil {
			return nil, err
		}
	}
	if missing || !now.Before(record.RotateAt) {
		if err = record.rotate(now); err != nil {
			return nil, err
		}
		generation++
		sealed, err = sealAuthority(h.config, generation, &record)
		if err != nil {
			return nil, err
		}
		if missing {
			err = one(ctx, tx, "INSERT INTO gantry_authority(id,generation,sealed) VALUES('fleet',$1,$2)", generation, sealed)
		} else {
			err = one(ctx, tx, "UPDATE gantry_authority SET generation=$1,sealed=$2 WHERE id='fleet' AND generation=$3", generation, sealed, generation-1)
		}
		if err != nil {
			return nil, err
		}
	}
	return record.activate(h.config.ControllerTLS, generation, sealed, now)
}

func (h *hub) maintainAuthority(ctx context.Context) {
	ticker := time.NewTicker(min(time.Minute, h.config.ControllerTLS.Lifetime/10))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			next, err := transact(ctx, h, func(ctx context.Context, tx *sql.Tx) (*fleetAuthority, error) {
				return h.loadAuthority(ctx, tx, false)
			})
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("fleet CA refresh failed, keeping current valid credentials")
				}
				continue
			}
			if previous := h.credentials.issuer.Swap(next); previous != next {
				slog.Info("hub TLS identity renewed", "authority", next.generation, "expires", next.server.keyPair.Leaf.NotAfter)
			}
		}
	}
}
