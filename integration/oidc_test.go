//go:build integration

package integration_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (h *harness) oidc() string {
	t := h.t
	secret := key()
	h.env = append(h.env, "GANTRY_OIDC_SECRET="+secret)
	signingKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signingKey}, nil)
	require.NoError(t, err)
	auth := make(chan url.Values, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		send := func(v any) { assert.NoError(t, json.NewEncoder(w).Encode(v)) }
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			send(document{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			send(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &signingKey.PublicKey, Use: "sig", Algorithm: "RS256"}}})
		case "/authorize":
			assert.Equal(t, "S256", r.URL.Query().Get("code_challenge_method"))
			auth <- r.URL.Query()
			http.Redirect(w, r, h.primary+"/auth/callback?code=local&state="+r.URL.Query().Get("state"), http.StatusFound)
		case "/token":
			select {
			case q := <-auth:
				user, pass, _ := r.BasicAuth()
				challenge := sha256.Sum256([]byte(r.FormValue("code_verifier")))
				if user != "gantry" || pass != secret || base64.RawURLEncoding.EncodeToString(challenge[:]) != q.Get("code_challenge") {
					http.Error(w, "invalid exchange", http.StatusUnauthorized)
					return
				}
				raw, _ := json.Marshal(document{"iss": issuer, "sub": "tester", "aud": "gantry", "nonce": q.Get("nonce"), "exp": time.Now().Add(10 * time.Minute).Unix(), "iat": time.Now().Unix(), "groups": []string{"readers"}})
				sig, err := signer.Sign(raw)
				if !assert.NoError(t, err) {
					return
				}
				id, err := sig.CompactSerialize()
				if !assert.NoError(t, err) {
					return
				}
				send(document{"id_token": id, "access_token": "local-only", "token_type": "Bearer"})
			default:
				http.Error(w, "expired", http.StatusUnauthorized)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	h.oidcURL = srv.URL
	return h.oidcSettings()
}

func (h *harness) oidcSettings() string {
	return fmt.Sprintf("oidc:\n  issuer: %s\n  clientID: gantry\n  clientSecretEnv: GANTRY_OIDC_SECRET\n", h.oidcURL)
}

func (h *harness) checkLogin() {
	t := h.t
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	redirect := func(target string, cookie *http.Cookie) (string, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequest("GET", target, nil)
		require.NoError(t, err)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		require.True(t, resp.StatusCode == 302 || resp.StatusCode == 303, "redirect returned %d", resp.StatusCode)
		return resp.Header.Get("Location"), resp.Cookies()
	}
	url1, cookies := redirect(h.primary+"/auth/oidc", nil)
	require.Len(t, cookies, 1)
	callback, _ := redirect(url1, nil)
	h.do("GET", callback, "", nil, nil, http.StatusUnauthorized)
	url2, err := url.Parse(callback)
	require.NoError(t, err)
	final, sessions := redirect(h.secondary+url2.RequestURI(), cookies[0])
	assert.Equal(t, "/", final)
	require.Len(t, sessions, 2)
	v, _ := h.do("GET", h.primary+"/api/v1/fleet", "", nil, map[string]string{"Cookie": sessions[1].String()}, 200)
	assert.Equal(t, "oidc:tester", v["user"].(document)["actor"])
	assert.Len(t, v["clusters"], 3)
	h.do("GET", callback, "", nil, map[string]string{"Cookie": cookies[0].String()}, http.StatusUnauthorized)
}
