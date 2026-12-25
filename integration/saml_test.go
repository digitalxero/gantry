//go:build integration

package integration_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type issuer struct {
	authority *saml.IdentityProvider
	service   *saml.EntityDescriptor
}

func (i *issuer) GetServiceProvider(_ *http.Request, id string) (*saml.EntityDescriptor, error) {
	if i.service == nil || i.service.EntityID != id {
		return nil, errors.New("unknown test service")
	}
	return i.service, nil
}

func pair(t *testing.T) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return key, cert
}

func (h *harness) samlConfig() string {
	key, cert := pair(h.t)
	spKey, spCert := pair(h.t)
	issuerURL, _ := url.Parse("https://identity.example.org/metadata")
	loginURL, _ := url.Parse("https://identity.example.org/login")
	h.idp = &issuer{}
	h.idp.authority = &saml.IdentityProvider{
		Key: key, Certificate: cert, MetadataURL: *issuerURL, SSOURL: *loginURL, WantAuthnRequestsSigned: true,
		ServiceProviderProvider: h.idp, SignatureMethod: dsig.RSASHA256SignatureMethod,
		NameIDFormats: []saml.NameIDFormat{saml.PersistentNameIDFormat},
	}
	metadata, err := xml.Marshal(h.idp.authority.Metadata())
	require.NoError(h.t, err)
	h.env = append(h.env, "GANTRY_IDP="+string(metadata),
		"GANTRY_SAML_KEY="+string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(spKey)})),
		"GANTRY_SAML_CERT="+string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: spCert.Raw})))
	return `saml:
  idpMetadataEnv: GANTRY_IDP
  certificateEnv: GANTRY_SAML_CERT
  privateKeyEnv: GANTRY_SAML_KEY
  groupsAttribute: urn:oid:1.3.6.1.4.1.5923.1.1.1.1
`
}

func (h *harness) checkSAML() {
	t := h.t
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	metadata, err := client.Get(h.primary + "/auth/saml/metadata")
	require.NoError(t, err)
	defer func() { assert.NoError(t, metadata.Body.Close()) }()
	h.idp.service = new(saml.EntityDescriptor)
	require.NoError(t, xml.NewDecoder(metadata.Body).Decode(h.idp.service))
	start, err := client.Get(h.primary + "/auth/saml")
	require.NoError(t, err)
	defer func() { assert.NoError(t, start.Body.Close()) }()
	require.Equal(t, 302, start.StatusCode)
	require.Len(t, start.Cookies(), 1)
	get, err := http.NewRequest("GET", start.Header.Get("Location"), nil)
	require.NoError(t, err)
	auth, err := saml.NewIdpAuthnRequest(h.idp.authority, get)
	require.NoError(t, err)
	require.NoError(t, auth.Validate())
	session := &saml.Session{ID: key(), NameID: "shipping-reader", NameIDFormat: string(saml.PersistentNameIDFormat),
		CreateTime: time.Now(), ExpireTime: time.Now().Add(time.Hour), Groups: []string{"readers"}}
	require.NoError(t, saml.DefaultAssertionMaker{}.MakeAssertion(auth, session))
	form, err := auth.PostBinding()
	require.NoError(t, err)
	assert.Equal(t, h.primary+"/auth/saml/acs", form.URL)
	post := func(withCookie bool, want int) []*http.Cookie {
		t.Helper()
		values := url.Values{"RelayState": {form.RelayState}, "SAMLResponse": {form.SAMLResponse}}
		req, err := http.NewRequest("POST", h.secondary+"/auth/saml/acs", strings.NewReader(values.Encode()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://identity.example.org")
		if withCookie {
			req.AddCookie(start.Cookies()[0])
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		require.Equal(t, want, resp.StatusCode)
		return resp.Cookies()
	}
	post(false, 401)
	cookies := post(true, 303)
	require.Len(t, cookies, 2)
	identity, _ := h.do("GET", h.primary+"/api/v1/fleet", "", nil, map[string]string{"Cookie": cookies[1].Name + "=" + cookies[1].Value}, 200)
	require.Equal(t, "saml:shipping-reader", identity["user"].(document)["actor"])
	assert.Len(t, identity["clusters"], 3)
	post(true, 401)
}
