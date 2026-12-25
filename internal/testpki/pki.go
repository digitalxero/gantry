// Package testpki creates short-lived identities for disposable Gantry
// environments. CA keys are never written to disk or included in Gantry.
package testpki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type issuer struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

func template(name string) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		Subject:   pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(3 * time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
	}
}

func authority(name string) (*issuer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	ca := template(name)
	ca.IsCA, ca.KeyUsage = true, x509.KeyUsageCertSign
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return &issuer{key, cert}, err
}

func (i *issuer) write(dir string, leaf *x509.Certificate, peers *issuer) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, i.cert, &key.PublicKey, i.key)
	if err != nil {
		return err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for name, block := range map[string]*pem.Block{
		"ca.crt":  {Type: "CERTIFICATE", Bytes: peers.cert.Raw},
		"tls.crt": {Type: "CERTIFICATE", Bytes: der},
		"tls.key": {Type: "PRIVATE KEY", Bytes: private},
	} {
		if err = os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0600); err != nil {
			return err
		}
	}
	return nil
}

// Issue writes one server and one client identity per named cluster. Tests
// can adjust leaf templates to exercise invalid peer and local certificates.
func Issue(root, host string, ids []string, adjust func(string, *x509.Certificate)) error {
	hubs, err := authority("Test hub authority")
	if err != nil {
		return err
	}
	clients, err := authority("Test controller authority")
	if err != nil {
		return err
	}
	hub := template("hub")
	hub.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if ip := net.ParseIP(host); ip != nil {
		hub.IPAddresses = []net.IP{ip}
	} else {
		hub.DNSNames = []string{host}
	}
	if adjust != nil {
		adjust("hub", hub)
	}
	if err = hubs.write(filepath.Join(root, "hub"), hub, clients); err != nil {
		return err
	}
	for _, id := range ids {
		if id == "hub" || id == "." || !filepath.IsLocal(id) || filepath.Base(id) != id {
			return errors.New("invalid fixture name")
		}
		client := template(id)
		client.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		client.URIs = []*url.URL{{Scheme: "spiffe", Host: "fleet.example.org", Path: "/gantry/controller/" + id}}
		if adjust != nil {
			adjust(id, client)
		}
		if err = clients.write(filepath.Join(root, id), client, hubs); err != nil {
			return err
		}
	}
	return nil
}
