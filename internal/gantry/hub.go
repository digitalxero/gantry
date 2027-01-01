package gantry

import (
	"bytes"
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/crewjam/saml"
	clouddb "go.digitalxero.dev/cloud-db"
	"golang.org/x/oauth2"
	strictjson "sigs.k8s.io/json"
)

//go:embed web/*
var web embed.FS

type hub struct {
	updates updateService
	// Closed when the process is asked to stop. Held receives return
	// early; work that was already accepted keeps its own request context.
	stopping    <-chan struct{}
	pushSlots   chan struct{}
	jobWrites   chan struct{}
	leaseWrites chan struct{}
	config      *hubConfig
	credentials *controllerCredentials
	db          clouddb.DB
	wakes       map[string]*wakeup
	bus         *wakeBus
	oauth       *oauth2.Config
	verifier    *oidc.IDTokenVerifier
	saml        *saml.ServiceProvider
}

type httpError struct {
	code    int
	message string
}

func (e *httpError) Error() string           { return e.message }
func problem(code int, message string) error { return &httpError{code, message} }

type endpoint func(http.ResponseWriter, *http.Request) (any, error)
type userEndpoint func(*http.Request, identity) (any, error)
type controllerEndpoint func(*http.Request, string) (any, error)

func runHub(ctx context.Context, cfg *hubConfig) error {
	credentials := &controllerCredentials{files: cfg.ControllerTLS}
	if !cfg.ControllerTLS.managed() {
		if _, err := credentials.load(); err != nil {
			return fmt.Errorf("hub controllerTLS: %w", err)
		}
	}
	for _, path := range []string{"web/console.js", "web/console.css"} {
		if _, err := fs.Stat(web, path); err != nil {
			return errors.New("missing Beacon bundle, run task product before starting the hub")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Bind both ports before advancing the shared configuration revision.
	public, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer closeResource(public)
	controllers, err := net.Listen("tcp", cfg.ControllerListen)
	if err != nil {
		return err
	}
	defer closeResource(controllers)
	// Keep lease extensions and readiness out of a large backlog of
	// claims or checkpoints. Limit individual writer transactions only.
	const leaseWriters = 5
	const otherWriters = 3
	h := &hub{
		config: cfg, credentials: credentials, wakes: map[string]*wakeup{}, stopping: ctx.Done(),
		pushSlots:   make(chan struct{}, 3),
		leaseWrites: make(chan struct{}, leaseWriters),
		jobWrites:   make(chan struct{}, clouddb.DefaultMaxOpenConns-leaseWriters-otherWriters),
	}
	for id := range cfg.Clusters {
		h.wakes[id] = new(wakeup)
		h.wakes[id].broadcast()
	}
	if err := h.initSAML(); err != nil {
		return err
	}
	if err := h.initOIDC(ctx); err != nil {
		return err
	}
	if err := h.initDB(ctx); err != nil {
		return err
	}
	defer closeResource(h.db)
	if cfg.ControllerTLS.managed() {
		go h.maintainAuthority(ctx)
	}
	if err := h.updates.start(ctx, cfg.Updates); err != nil {
		return err
	}
	h.bus = newBus(ctx, cfg, h.wakes)
	go h.cleanup(ctx)
	done := make(chan error, 2)
	go func() { done <- serveListener(ctx, public, h.routes(), nil) }()
	go func() { done <- serveListener(ctx, controllers, h.controllerRoutes(), credentials.serverConfig(cfg)) }()
	err = <-done
	cancel()
	return errors.Join(err, <-done)
}

func serve(ctx context.Context, addr string, handler http.Handler) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serveListener(ctx, listener, handler, nil)
}

// How long an accepted request may keep running after a stop signal.
const drainPeriod = 10 * time.Second

func serveListener(ctx context.Context, listener net.Listener, handler http.Handler, mtls *tls.Config) error {
	// The stop signal closes the listener. It must not cancel requests that
	// were already accepted, or the drain period could never let a receipt,
	// lease renewal or webhook commit. Abandon them only when it runs out.
	requests, abandon := context.WithCancel(context.WithoutCancel(ctx))
	defer abandon()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return requests }}
	transport := "http"
	if mtls != nil {
		transport = "mtls"
		// Reauthenticate on each operation, including the next held receive.
		server.SetKeepAlivesEnabled(false)
		server.Protocols = new(http.Protocols)
		server.Protocols.SetHTTP1(true)
		listener = tls.NewListener(listener, mtls)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("listening", "address", listener.Addr().String(), "transport", transport, "version", version)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), drainPeriod)
		defer cancel()
		if err := server.Shutdown(stop); err != nil {
			abandon()
			_ = server.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func (h *hub) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("POST /internal/wake", h.bus.receive)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		// ReadCtx already requires a healthy writer on entry. Recheck the
		// circuit after the query, since a dial waiting for the writer can
		// succeed just as the background probes take the pool out of service.
		if _, err := h.credentials.load(); err != nil || h.current(r.Context()) != nil || !h.db.IsHealthy() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		health(w, r)
	})
	mux.HandleFunc("GET /api/v1/login", h.api(func(http.ResponseWriter, *http.Request) (any, error) {
		return map[string]bool{"oidc": h.oauth != nil, "saml": h.saml != nil, "token": len(h.config.Users) > 0}, nil
	}))
	mux.HandleFunc("POST /api/v1/login", h.api(h.login))
	mux.HandleFunc("POST /api/v1/logout", h.api(h.logout))
	if h.saml != nil {
		mux.HandleFunc("GET /auth/saml", h.api(h.startSAML))
		mux.HandleFunc("GET /auth/saml/metadata", h.api(h.metadata))
		mux.HandleFunc("POST /auth/saml/acs", h.serveEndpoint(h.acceptSAML, samlPost))
	}
	if h.oauth != nil {
		mux.HandleFunc("GET /auth/oidc", h.api(h.startLogin))
		mux.HandleFunc("GET /auth/callback", h.api(h.callback))
	}
	mux.HandleFunc("GET /api/v1/fleet", h.user(h.fleet))
	mux.HandleFunc("GET /api/v1/updates", h.user(h.updateStatus))
	mux.HandleFunc("POST /api/v1/updates/check", h.user(h.updateStatus))
	mux.HandleFunc("POST /api/v1/updates/hub", h.user(h.upgradeHub))
	mux.HandleFunc("GET /api/v1/releases/{id}", h.user(h.delivery))
	mux.HandleFunc("POST /api/v1/targets", h.user(h.targets))
	mux.HandleFunc("PATCH /api/v1/clusters/{id}/labels", h.user(h.editLabels))
	mux.HandleFunc("POST /api/v1/plans", h.user(h.plan))
	mux.HandleFunc("POST /api/v1/plans/{id}/approve", h.user(h.approve))
	mux.HandleFunc("POST /api/v1/hooks/github/{app}", h.api(h.github))
	mux.HandleFunc("POST /api/v1/clusters/{id}/previews", h.user(h.preview))
	mux.HandleFunc("POST /api/v1/clusters/{id}/upgrades", h.user(h.upgrade))
	if h.config.ControllerTLS.managed() {
		mux.HandleFunc("POST /api/v1/clusters/{id}/certificates", h.user(h.enrollController))
		mux.HandleFunc("POST /api/v1/clusters/{id}/certificates/revoke", h.user(h.revokeController))
	}
	mux.HandleFunc("POST /api/v1/controller/", http.NotFound)
	mux.HandleFunc("GET /api/", http.NotFound)
	assets, _ := fs.Sub(web, "web")
	mux.Handle("GET /", http.FileServerFS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; font-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

func (h *hub) controllerRoutes() http.Handler {
	mux := http.NewServeMux()
	if h.config.ControllerTLS.managed() {
		mux.HandleFunc("POST /api/v1/controller/certificates/renew", h.controller(h.renewCertificate))
	}
	mux.HandleFunc("POST /api/v1/controller/next", h.controller(h.next))
	mux.HandleFunc("POST /api/v1/controller/renew", h.controller(h.renew))
	mux.HandleFunc("POST /api/v1/controller/prepare", h.controller(h.prepare))
	mux.HandleFunc("POST /api/v1/controller/progress", h.controller(h.progress))
	mux.HandleFunc("POST /api/v1/controller/samples", h.controller(h.samples))
	mux.HandleFunc("POST /api/v1/controller/ack", h.controller(h.ack))
	return mux
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(200)
	_, _ = io.WriteString(w, "ok\n")
}

type endpointKind int

const (
	publicAPI endpointKind = iota
	samlPost
	controllerAPI
)

func (h *hub) api(fn endpoint) http.HandlerFunc { return h.serveEndpoint(fn, publicAPI) }
func (h *hub) serveEndpoint(fn endpoint, kind endpointKind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		var output any
		var err error
		// Controller handlers always validate configuration and enrollment in
		// their writer transaction, including every wake and lease renewal.
		if kind != controllerAPI {
			err = h.current(r.Context())
		}
		if err == nil && r.Method != "GET" {
			origin := r.Header.Get("Origin")
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			switch {
			case kind == samlPost:
				if media != "application/x-www-form-urlencoded" {
					err = problem(415, "expected SAML POST binding")
				}
			case origin != "" && origin != h.config.PublicURL:
				err = problem(403, "invalid origin")
			case media != "application/json":
				err = problem(415, "expected application/json")
			}
		}
		if err == nil {
			output, err = fn(w, r)
		}
		if err != nil {
			var issue *httpError
			switch {
			case errors.As(err, &issue):
			case r.Context().Err() != nil:
				// The caller left or the drain period ended. An unwritten
				// response defaults to 200 with no body, which a controller
				// or webhook sender would take for a committed request.
				issue = &httpError{503, "request cancelled"}
			default:
				code := h.db.SQLState(err)
				slog.Error("request failed", "handler", r.Pattern, "class", fmt.Sprintf("%T", err), "sqlstate", code)
				issue = &httpError{503, "service unavailable"}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(issue.code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": issue.message})
			return
		}
		if output == nil {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(output)
	}
}

func decode(r *http.Request, out any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return problem(400, "request exceeds size limit or is incomplete")
	}
	raw = bytes.TrimSpace(raw)
	issues, err := strictjson.UnmarshalStrict(raw, out)
	if len(raw) == 0 || raw[0] != '{' || err != nil || len(issues) != 0 {
		return problem(400, "invalid request body")
	}
	return nil
}
