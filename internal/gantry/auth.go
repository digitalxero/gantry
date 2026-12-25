package gantry

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	clouddb "go.digitalxero.dev/cloud-db"
	"golang.org/x/oauth2"
)

type identity struct {
	Actor string   `json:"actor"`
	Teams []string `json:"teams"`
}

func (h *hub) allows(who identity, action, cluster, app string) bool {
	c := h.config.Clusters[cluster]
	if c == nil {
		return false
	}
	for _, r := range h.config.Roles {
		if !slices.Contains(r.Actions, action) {
			continue
		}
		if !slices.Contains(r.Users, who.Actor) && !slices.ContainsFunc(who.Teams, func(team string) bool { return slices.Contains(r.Teams, team) }) {
			continue
		}
		if !slices.Contains(r.Clusters, cluster) && !slices.Contains(r.Clusters, "*") && !slices.Contains(r.Groups, c.Group) {
			continue
		}
		if app != "" && len(r.Applications) > 0 && !slices.Contains(r.Applications, app) && !slices.Contains(r.Applications, "*") {
			continue
		}
		return true
	}
	return false
}

func (h *hub) fullScope(who identity, action string, c *clusterState) bool {
	if !h.allows(who, action, c.ID, "") {
		return false
	}
	for app := range c.Installed {
		if !h.allows(who, "view", c.ID, app) || !h.allows(who, action, c.ID, app) {
			return false
		}
	}
	for _, app := range c.Incomplete {
		if !h.allows(who, "view", c.ID, app) || !h.allows(who, action, c.ID, app) {
			return false
		}
	}
	return true
}

func (h *hub) token(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return h.config.tokens[digest([]byte(token))]
}

func (h *hub) controller(fn controllerEndpoint) http.HandlerFunc {
	return h.serveEndpoint(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id, ok := strings.CutPrefix(h.token(r), "cluster:")
		if !ok || id == "" || h.config.authenticatedCluster(r.TLS) != id {
			return nil, problem(401, "controller credential required")
		}
		return fn(r, id)
	}, controllerAPI)
}

func (h *hub) user(fn userEndpoint) http.HandlerFunc {
	return h.api(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var u identity
		if r.Header.Get("Authorization") != "" {
			u.Actor = h.token(r)
			id, ok := strings.CutPrefix(u.Actor, "user:")
			if !ok {
				return nil, problem(401, "operator credential required")
			}
			u.Teams = h.config.Users[id].Teams
		} else {
			cookie, err := r.Cookie("gantry_session")
			if err != nil {
				return nil, problem(401, "sign in to Gantry")
			}
			if r.Method != "GET" && r.Header.Get("Origin") != h.config.PublicURL {
				return nil, problem(403, "session requests require a matching origin")
			}
			err = h.db.ReadCtx(clouddb.WithForceWriter(r.Context()), func(ctx context.Context, q clouddb.Querier) error {
				now, err := dbNow(ctx, q)
				if err != nil {
					return err
				}
				var teams string
				err = q.QueryRowContext(ctx, `SELECT actor,teams FROM gantry_sessions
					WHERE id=$1 AND config_hash=$2 AND expires>$3`, digest([]byte(cookie.Value)), h.config.hash, now).Scan(&u.Actor, &teams)
				if err != nil {
					return err
				}
				return json.Unmarshal([]byte(teams), &u.Teams)
			})
			if errors.Is(err, sql.ErrNoRows) {
				return nil, problem(401, "session expired")
			}
			if err != nil {
				return nil, err
			}
		}
		return fn(r, u)
	})
}

func (h *hub) cookie(w http.ResponseWriter, name, value string, duration time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Secure: strings.HasPrefix(h.config.PublicURL, "https:"), Path: "/",
		MaxAge: int(duration / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (h *hub) session(ctx context.Context, w http.ResponseWriter, u identity, ttl time.Duration) error {
	if ttl < time.Second || u.Actor == "" || len(u.Actor) > 512 {
		return problem(401, "invalid identity")
	}
	if !slices.ContainsFunc(sortedKeys(h.config.Clusters), func(id string) bool { return h.allows(u, "view", id, "") }) {
		return problem(403, "no fleet access assigned")
	}
	token := newID() + newID()
	teams, err := json.Marshal(u.Teams)
	if err != nil {
		return err
	}
	err = h.db.WriteCtx(ctx, func(ctx context.Context, q clouddb.Querier) error {
		now, err := dbNow(ctx, q)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO gantry_sessions(id,actor,teams,config_hash,expires) VALUES($1,$2,$3,$4,$5)",
			digest([]byte(token)), u.Actor, string(teams), h.config.hash, now+ttl.Milliseconds())
		return err
	})
	if err == nil {
		h.cookie(w, "gantry_session", token, ttl)
	}
	return err
}

func (h *hub) login(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Header.Get("Origin") != h.config.PublicURL {
		return nil, problem(403, "login requires the configured origin")
	}
	actor := h.token(r)
	id, ok := strings.CutPrefix(actor, "user:")
	if !ok {
		return nil, problem(401, "invalid user token")
	}
	u := identity{Actor: actor, Teams: h.config.Users[id].Teams}
	return u, h.session(r.Context(), w, u, time.Hour)
}
func (h *hub) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Header.Get("Origin") != h.config.PublicURL {
		return nil, problem(403, "logout requires the configured origin")
	}
	if cookie, err := r.Cookie("gantry_session"); err == nil {
		err = h.db.WriteCtx(r.Context(), func(ctx context.Context, q clouddb.Querier) error {
			_, e := q.ExecContext(ctx, "DELETE FROM gantry_sessions WHERE id=$1", digest([]byte(cookie.Value)))
			return e
		})
		if err != nil {
			return nil, err
		}
	}
	h.cookie(w, "gantry_session", "", -time.Second)
	return map[string]bool{"signedOut": true}, nil
}

func (h *hub) initOIDC(ctx context.Context) error {
	cfg := h.config.OIDC
	if cfg == nil {
		return nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, &http.Client{Timeout: 10 * time.Second}), cfg.Issuer)
	if err != nil {
		return errors.New("OIDC discovery failed")
	}
	h.oauth = &oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.secret, Endpoint: provider.Endpoint(),
		Scopes: append([]string{oidc.ScopeOpenID}, cfg.Scopes...), RedirectURL: h.config.PublicURL + "/auth/callback"}
	h.verifier = provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	return nil
}

func (h *hub) rememberLogin(ctx context.Context, state, nonce, verifier string) error {
	return h.db.WriteCtx(ctx, func(ctx context.Context, q clouddb.Querier) error {
		now, err := dbNow(ctx, q)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO gantry_logins(id,nonce,verifier,config_hash,expires) VALUES($1,$2,$3,$4,$5)",
			digest([]byte(state)), nonce, verifier, h.config.hash, now+300000)
		return err
	})
}
func (h *hub) consumeLogin(ctx context.Context, state string) (nonce, verifier string, err error) {
	id := digest([]byte(state))
	err = h.db.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		now, err := dbNow(ctx, tx)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, "SELECT nonce,verifier FROM gantry_logins WHERE id=$1 AND config_hash=$2 AND expires>$3", id, h.config.hash, now).Scan(&nonce, &verifier)
		if err != nil {
			return err
		}
		return one(ctx, tx, "DELETE FROM gantry_logins WHERE id=$1", id)
	})
	return nonce, verifier, err
}

func (h *hub) startLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	state, nonce, verifier := newID(), newID(), oauth2.GenerateVerifier()
	err := h.rememberLogin(r.Context(), "oidc/"+state, nonce, verifier)
	if err != nil {
		return nil, err
	}
	h.cookie(w, "gantry_state", state, 5*time.Minute)
	http.Redirect(w, r, h.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
	return nil, nil
}

func (h *hub) callback(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cookie, err := r.Cookie("gantry_state")
	state := r.URL.Query().Get("state")
	if err != nil || state == "" || !hmac.Equal([]byte(state), []byte(cookie.Value)) {
		return nil, problem(401, "invalid sign-in state")
	}
	h.cookie(w, "gantry_state", "", -time.Second)
	nonce, verifier, err := h.consumeLogin(ctx, "oidc/"+state)
	if err != nil {
		return nil, problem(401, "sign-in state expired or already used")
	}
	token, err := h.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, problem(401, "OIDC exchange failed")
	}
	raw, _ := token.Extra("id_token").(string)
	t, err := h.verifier.Verify(ctx, raw)
	if err != nil || t.Subject == "" || t.Nonce != nonce {
		return nil, problem(401, "invalid ID token")
	}
	var claims map[string]json.RawMessage
	if err = t.Claims(&claims); err != nil {
		return nil, problem(401, "invalid claims")
	}
	var azp string
	if claims["azp"] != nil || len(t.Audience) > 1 {
		if json.Unmarshal(claims["azp"], &azp) != nil || azp != h.oauth.ClientID {
			return nil, problem(401, "invalid authorized party")
		}
	}
	u := identity{Actor: "oidc:" + t.Subject}
	if raw := claims[h.config.OIDC.GroupsClaim]; raw != nil {
		if json.Unmarshal(raw, &u.Teams) != nil {
			return nil, problem(401, "expected a list of OIDC groups")
		}
	}
	if err = h.session(ctx, w, u, min(time.Hour, time.Until(t.Expiry))); err != nil {
		return nil, err
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil, nil
}
