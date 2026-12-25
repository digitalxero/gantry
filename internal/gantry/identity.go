package gantry

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	strictjson "sigs.k8s.io/json"
)

const identityLimit = 128 << 10

var errInvalidIdentity = errors.New("invalid managed controller identity, check the cluster, key, trust domain and validity period")

type controllerIdentity struct {
	Certificate string `json:"certificate"`
	CA          string `json:"ca"`
	Key         string `json:"key"`
}

func newRequest(id string) (certificateRequest, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return certificateRequest{}, nil, err
	}
	raw, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	return certificateRequest{ConfirmCluster: id, Request: raw}, key, err
}

// The local key never crosses the issuance API. Validate the returned leaf
// against its key, the configured identity and the chain before persisting.
func (c *controllerCredentials) identity(data []byte, previous *tlsMaterial) (*tlsMaterial, error) {
	var doc controllerIdentity
	if len(data) > identityLimit {
		return nil, errInvalidIdentity
	}
	if issues, err := strictjson.UnmarshalStrict(data, &doc); err != nil || len(issues) != 0 {
		return nil, errInvalidIdentity
	}
	m, err := c.parse([]byte(doc.Certificate), []byte(doc.Key), []byte(doc.CA))
	if err != nil {
		return nil, errInvalidIdentity
	}
	now := time.Now()
	if _, err = m.checked(now); err != nil {
		return nil, errInvalidIdentity
	}
	leaf := m.keyPair.Leaf
	if leaf.Subject.SerialNumber == "" || len(m.keyPair.Certificate) != 1 {
		return nil, errInvalidIdentity
	}
	verify := func(roots *x509.CertPool) error {
		_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		return err
	}
	if verify(m.peers) != nil {
		return nil, errInvalidIdentity
	}
	if previous != nil {
		old := previous.keyPair.Leaf
		if leaf.Subject.SerialNumber != old.Subject.SerialNumber || !leaf.NotBefore.After(old.NotBefore) || verify(previous.peers) != nil ||
			bytes.Equal(leaf.RawSubjectPublicKeyInfo, old.RawSubjectPublicKeyInfo) {
			return nil, errInvalidIdentity
		}
	}
	return m, nil
}

func (c *controllerCredentials) assemble(signed signedCertificate, key *ecdsa.PrivateKey, previous *tlsMaterial) ([]byte, *tlsMaterial, error) {
	raw, err := privatePEM(key)
	if err != nil {
		return nil, nil, err
	}
	doc := controllerIdentity{Certificate: signed.Certificate, CA: signed.CA, Key: string(raw)}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, nil, err
	}
	m, err := c.identity(data, previous)
	if err != nil {
		return nil, nil, err
	}
	return data, m, nil
}

func requestCertificate(ctx context.Context, client *http.Client, endpoint, token string, input certificateRequest) (signedCertificate, error) {
	var out signedCertificate
	body, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return out, errors.New("could not reach the certificate issuer, check the endpoint and TLS trust")
	}
	defer closeResource(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("certificate request rejected with HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, identityLimit+1))
	if err != nil || len(raw) > identityLimit {
		return out, errInvalidIdentity
	}
	return decodeCertificate(raw)
}

func decodeCertificate(raw []byte) (signedCertificate, error) {
	var out signedCertificate
	if issues, err := strictjson.UnmarshalStrict(raw, &out); err != nil || len(issues) != 0 || out.Certificate == "" || out.CA == "" {
		return signedCertificate{}, errInvalidIdentity
	}
	return out, nil
}

// An interrupt must release the reserved output file even when the operator
// is still waiting for approval. The CLI owns stdin for this single command.
func readApproval(ctx context.Context) (signedCertificate, error) {
	input := make(chan []byte, 1)
	go func() {
		scan := bufio.NewScanner(os.Stdin)
		scan.Buffer(nil, identityLimit)
		if scan.Scan() {
			input <- scan.Bytes()
		}
		close(input)
	}()
	select {
	case <-ctx.Done():
		return signedCertificate{}, ctx.Err()
	case raw := <-input:
		return decodeCertificate(raw)
	}
}

// The operator runs this before installing the controller. An SSO operator
// can exchange the public request and response through Beacon instead.
type enrollmentCommand struct {
	cluster, domain, hub, tokenEnv string
}

func (e enrollmentCommand) validate(out string) error {
	if !nameOK(e.cluster) || len(validation.IsDNS1123Subdomain(e.domain)) != 0 || !filepath.IsAbs(out) || filepath.Clean(out) != out {
		return errors.New("enroll requires -cluster ID -trust-domain DOMAIN -out /absolute/new/identity.json")
	}
	if e.hub != "" && (!publicURL(e.hub, false) || !envKey.MatchString(e.tokenEnv)) {
		return errors.New("enroll requires an HTTPS admin origin and an operator token variable (HTTP only on loopback)")
	}
	return nil
}

func (e enrollmentCommand) run(ctx context.Context, out string) error {
	input, key, err := newRequest(e.cluster)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create a new private identity file: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			reserved, statErr := f.Stat()
			_ = f.Close()
			if current, err := os.Lstat(out); statErr == nil && err == nil && os.SameFile(reserved, current) {
				removeTemporaryFile(out)
			}
		}
	}()
	var signed signedCertificate
	if e.hub != "" {
		token, err := readEnv(e.tokenEnv, true, 32)
		if err != nil {
			return err
		}
		client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRedirect,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13}, DisableKeepAlives: true}}
		signed, err = requestCertificate(ctx, client, e.hub+"/api/v1/clusters/"+e.cluster+"/certificates", token, input)
		if err != nil {
			return err
		}
	} else {
		fmt.Fprintf(os.Stderr, "In Beacon, open Controllers, manage %s and paste this public request.\n%s\nPaste the signed JSON response and press Enter.\n", e.cluster, base64.StdEncoding.EncodeToString(input.Request))
		signed, err = readApproval(ctx)
		if err != nil {
			return err
		}
	}
	c := &controllerCredentials{cluster: e.cluster, files: controllerTLSConfig{Mode: "managed", TrustDomain: e.domain}}
	data, m, err := c.assemble(signed, key, nil)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	complete = true
	fmt.Fprintf(os.Stderr, "Enrolled %s. Store the private file as identity.json before %s.\n", e.cluster, m.keyPair.Leaf.NotAfter.UTC().Format(time.RFC3339))
	return nil
}
