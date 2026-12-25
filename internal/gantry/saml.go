package gantry

import (
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/tls"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	dsig "github.com/russellhaering/goxmldsig"
	clouddb "go.digitalxero.dev/cloud-db"
)

type samlConfig struct {
	MetadataEnv     string `yaml:"idpMetadataEnv"`
	CertificateEnv  string `yaml:"certificateEnv"`
	PrivateKeyEnv   string `yaml:"privateKeyEnv"`
	GroupsAttribute string `yaml:"groupsAttribute"`
}

func (h *hub) initSAML() error {
	s := h.config.SAML
	if s == nil {
		return nil
	}
	meta, err := samlsp.ParseMetadata([]byte(os.Getenv(s.MetadataEnv)))
	if err != nil || meta.EntityID == "" || len(meta.IDPSSODescriptors) != 1 {
		return errors.New("provide one trusted SAML identity provider descriptor")
	}
	keys, err := tls.X509KeyPair([]byte(os.Getenv(s.CertificateEnv)), []byte(os.Getenv(s.PrivateKeyEnv)))
	if err != nil || keys.Leaf == nil || time.Now().Before(keys.Leaf.NotBefore) || !time.Now().Before(keys.Leaf.NotAfter) {
		return errors.New("provide a valid SAML service provider key pair")
	}
	key, ok := keys.PrivateKey.(*rsa.PrivateKey)
	if !ok || key.N.BitLen() < 2048 {
		return errors.New("SAML requires an RSA signing key of at least 2048 bits")
	}
	metadata, _ := url.Parse(h.config.PublicURL + "/auth/saml/metadata")
	acs, _ := url.Parse(h.config.PublicURL + "/auth/saml/acs")
	h.saml = &saml.ServiceProvider{
		EntityID: metadata.String(), MetadataURL: *metadata, AcsURL: *acs, IDPMetadata: meta,
		Key: key, Certificate: keys.Leaf, SignatureMethod: dsig.RSASHA256SignatureMethod,
		AuthnNameIDFormat: saml.PersistentNameIDFormat, AssertionConsumerServiceBindings: []string{saml.HTTPPostBinding},
		RejectSHA1Signatures: true, RejectExpiredIDPMetadata: true, RejectUnknownConditions: true,
		RequireSignedResponseForCBC: true, AllowIDPInitiated: false,
	}
	if !publicURL(h.saml.GetSSOBindingLocation(saml.HTTPRedirectBinding), true) {
		return errors.New("SAML requires a trusted HTTPS redirect endpoint")
	}
	return nil
}

func (h *hub) metadata(w http.ResponseWriter, _ *http.Request) (any, error) {
	b, err := xml.Marshal(h.saml.Metadata())
	if err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(b)
	return nil, nil
}

// Only the short-lived correlation cookie needs to survive a cross-site
// form POST. The authenticated session cookie remains SameSite=Lax.
func (h *hub) samlCookie(w http.ResponseWriter, state string, age int) {
	secure := strings.HasPrefix(h.config.PublicURL, "https:")
	mode := http.SameSiteLaxMode
	if secure {
		mode = http.SameSiteNoneMode
	}
	http.SetCookie(w, &http.Cookie{Name: "gantry_saml", Value: state, Path: "/auth/saml/acs", Secure: secure, HttpOnly: true, SameSite: mode, MaxAge: age})
}
func (h *hub) startSAML(w http.ResponseWriter, r *http.Request) (any, error) {
	location := h.saml.GetSSOBindingLocation(saml.HTTPRedirectBinding)
	req, err := h.saml.MakeAuthenticationRequest(location, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		return nil, problem(503, "cannot create SAML request")
	}
	state := newID()
	redirect, err := req.Redirect(state, h.saml)
	if err != nil {
		return nil, problem(503, "cannot sign SAML request")
	}
	if err = h.rememberLogin(r.Context(), "saml/"+state, req.ID, "saml"); err != nil {
		return nil, err
	}
	h.samlCookie(w, state, 300)
	http.Redirect(w, r, redirect.String(), http.StatusFound)
	return nil, nil
}

type assertionCache struct {
	ctx context.Context
	db  clouddb.DB
}

// Assertion IDs and browser challenges have separate key spaces. A unique
// insert denies reuse even if two hub replicas receive the same assertion.
func (c assertionCache) Consume(id string, expires time.Time) error {
	err := c.db.WriteCtx(c.ctx, func(ctx context.Context, q clouddb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO gantry_logins(id,nonce,verifier,config_hash,expires) VALUES($1,'','saml-assertion','',$2)",
			digest([]byte("assertion/"+id)), expires.UnixMilli())
		return err
	})
	if c.db.SQLState(err) == clouddb.SQLStateUniqueViolation {
		return saml.ErrAssertionReplayed
	}
	return err
}

func (h *hub) acceptSAML(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if r.ParseForm() != nil || len(r.PostForm["SAMLResponse"]) != 1 || len(r.PostForm["RelayState"]) != 1 {
		return nil, problem(400, "invalid SAML POST")
	}
	state := r.PostForm.Get("RelayState")
	cookie, err := r.Cookie("gantry_saml")
	if err != nil || state == "" || !hmac.Equal([]byte(state), []byte(cookie.Value)) {
		return nil, problem(401, "invalid SAML state")
	}
	h.samlCookie(w, "", -1)
	id, _, err := h.consumeLogin(ctx, "saml/"+state)
	if err != nil {
		return nil, problem(401, "SAML login expired or already used")
	}
	data, err := base64.StdEncoding.DecodeString(r.PostForm.Get("SAMLResponse"))
	if err != nil {
		return nil, problem(400, "invalid SAML response encoding")
	}
	sp := *h.saml
	sp.ReplayCache = assertionCache{ctx, h.db}
	assertion, err := sp.ParseXMLResponse(data, []string{id}, sp.AcsURL)
	if err != nil || assertion.Subject == nil || assertion.Subject.NameID == nil || assertion.Subject.NameID.Value == "" ||
		assertion.Subject.NameID.Format != string(saml.PersistentNameIDFormat) || len(assertion.AuthnStatements) == 0 ||
		assertion.Conditions == nil || len(assertion.Conditions.AudienceRestrictions) == 0 {
		return nil, problem(401, "invalid SAML assertion")
	}
	u := identity{Actor: "saml:" + assertion.Subject.NameID.Value}
	for _, statement := range assertion.AttributeStatements {
		for _, a := range statement.Attributes {
			if a.Name != h.config.SAML.GroupsAttribute {
				continue
			}
			for _, v := range a.Values {
				if !v.Nil && v.Value != "" {
					u.Teams = append(u.Teams, v.Value)
				}
			}
		}
	}
	ttl := time.Hour
	for _, login := range assertion.AuthnStatements {
		if login.SessionNotOnOrAfter != nil {
			ttl = min(ttl, time.Until(*login.SessionNotOnOrAfter))
		}
	}
	if err = h.session(ctx, w, u, ttl); err != nil {
		return nil, err
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil, nil
}
