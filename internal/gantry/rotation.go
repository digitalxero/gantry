package gantry

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const identityField = "identity.json"

var (
	errIdentityRead    = errors.New("cannot read controller identity storage")
	errIdentityWrite   = errors.New("cannot persist the new controller identity")
	errIdentityChanged = errors.New("another writer updated the controller identity")
)

// A dedicated Secret gives all replicas one durable identity. Its resource
// version is the compare-and-swap token. A local file has a single owner.
type identityStore struct {
	file, name string
	secrets    dynamic.ResourceInterface
}

func newIdentityStore(f controllerTLSConfig, client dynamic.Interface) identityStore {
	if f.IdentityFile != "" {
		return identityStore{file: f.IdentityFile}
	}
	secrets := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(f.SecretNamespace)
	return identityStore{name: f.SecretName, secrets: secrets}
}

type storedIdentity struct {
	data   []byte
	secret *unstructured.Unstructured
}

func (s identityStore) read(ctx context.Context) (storedIdentity, error) {
	if s.file != "" {
		info, err := os.Lstat(s.file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > identityLimit {
			return storedIdentity{}, errInvalidIdentity
		}
		data, err := os.ReadFile(s.file)
		if err != nil {
			return storedIdentity{}, errIdentityRead
		}
		return storedIdentity{data: data}, nil
	}
	obj, err := s.secrets.Get(ctx, s.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return storedIdentity{}, errInvalidIdentity
	}
	if err != nil {
		return storedIdentity{}, errIdentityRead
	}
	data, _, err := unstructured.NestedStringMap(obj.Object, "data")
	if err != nil || len(data) != 1 || obj.Object["type"] != "Opaque" || obj.Object["immutable"] == true || obj.GetResourceVersion() == "" ||
		len(data[identityField]) > base64.StdEncoding.EncodedLen(identityLimit) {
		return storedIdentity{}, errInvalidIdentity
	}
	raw, err := base64.StdEncoding.DecodeString(data[identityField])
	if err != nil || len(raw) == 0 {
		return storedIdentity{}, errInvalidIdentity
	}
	return storedIdentity{data: raw, secret: obj}, nil
}

func (s identityStore) replace(ctx context.Context, old storedIdentity, data []byte) error {
	if s.file != "" {
		dir := filepath.Dir(s.file)
		f, err := os.CreateTemp(dir, ".gantry-identity-*")
		if err != nil {
			return errIdentityWrite
		}
		defer removeTemporaryFile(f.Name())
		if _, err = f.Write(data); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return errIdentityWrite
		}
		current, err := s.read(ctx)
		if err != nil {
			return err
		}
		if !bytes.Equal(current.data, old.data) {
			return errIdentityChanged
		}
		if os.Rename(f.Name(), s.file) != nil {
			return errIdentityWrite
		}
		parent, err := os.Open(dir)
		if err != nil {
			return errIdentityWrite
		}
		defer closeResource(parent)
		if parent.Sync() != nil {
			return errIdentityWrite
		}
		return nil
	}
	obj := old.secret.DeepCopy()
	if unstructured.SetNestedField(obj.Object, base64.StdEncoding.EncodeToString(data), "data", identityField) != nil {
		return errIdentityWrite
	}
	updated, err := s.secrets.Update(ctx, obj, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return errIdentityChanged
	}
	if err != nil {
		return errIdentityWrite
	}
	written, _, err := unstructured.NestedString(updated.Object, "data", identityField)
	if err != nil || written != base64.StdEncoding.EncodeToString(data) {
		return errIdentityWrite
	}
	return nil
}

func (c *controllerCredentials) readIdentity(ctx context.Context, store identityStore) (storedIdentity, error) {
	old, err := store.read(ctx)
	if err != nil {
		// A transient API outage need not interrupt an unexpired identity.
		if errors.Is(err, errInvalidIdentity) {
			c.last.Store(nil)
		}
		return storedIdentity{}, err
	}
	m, err := c.identity(old.data, nil)
	c.last.Store(m)
	return old, err
}

func (c *controllerCredentials) rotate(ctx context.Context, store identityStore, cfg *controllerConfig, old storedIdentity) error {
	m := c.last.Load()
	if m == nil || time.Now().Before(renewalTime(m.keyPair.Leaf)) {
		return nil
	}
	input, key, err := newRequest(c.cluster)
	if err != nil {
		return err
	}
	signed, err := requestCertificate(ctx, c.client(), cfg.HubURL+"/api/v1/controller/certificates/renew", cfg.token, input)
	if err != nil {
		return err
	}
	data, next, err := c.assemble(signed, key, m)
	if err != nil {
		return err
	}
	if err = store.replace(ctx, old, data); err != nil {
		if errors.Is(err, errIdentityChanged) {
			_, err = c.readIdentity(ctx, store)
		}
		return err
	}
	c.last.Store(next)
	slog.Info("controller TLS identity renewed", "cluster", c.cluster, "expires", next.keyPair.Leaf.NotAfter)
	return nil
}

func (c *controllerCredentials) maintainIdentity(ctx context.Context, store identityStore, cfg *controllerConfig) {
	for ctx.Err() == nil {
		old, err := c.readIdentity(ctx, store)
		if err == nil {
			err = c.rotate(ctx, store, cfg, old)
		}
		delay := 5 * time.Second
		if err != nil && ctx.Err() == nil {
			slog.Warn("controller identity refresh failed", "error", err)
		} else if m := c.last.Load(); m != nil {
			delay = max(delay, min(time.Minute, time.Until(renewalTime(m.keyPair.Leaf))))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
