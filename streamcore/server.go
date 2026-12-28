package streamcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/metrics"
	"github.com/streamcoreai/streamcore-server/internal/peer"
	"github.com/streamcoreai/streamcore-server/internal/plugin"
	"github.com/streamcoreai/streamcore-server/internal/rag"
	"github.com/streamcoreai/streamcore-server/internal/session"
	"github.com/streamcoreai/streamcore-server/internal/signaling"
	turnserver "github.com/streamcoreai/streamcore-server/internal/turn"
)

// Server is a StreamCore voice agent server, built by New and run by Run.
type Server struct {
	cfg      *Config
	started  time.Time
	build    buildInfo
	sessions *session.Manager
	plugins  *plugin.Manager
	turn     io.Closer
	debug    *http.Server
	metrics  *http.Server
	http     *http.Server
	events   *eventSender
}

// New builds a server from a loaded configuration. It starts the plugins, the
// TURN server and the debug listener, so a non-nil Server must be given to
// Run or closed with Close. Nothing answers on the public port until Run.
func New(cfg *Config, opts Options) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("streamcore: nil config")
	}
	s := &Server{cfg: cfg, started: time.Now(), build: buildFor(opts.Build)}
	log.Printf("streamcore-server %s (commit %s, built %s, %s)", s.build.Version, s.build.Commit, s.build.Built, s.build.Go)

	hooks, events, err := sessionHooks(cfg, opts)
	if err != nil {
		return nil, err
	}
	s.events = events

	if s.debug, err = startDebugServer(cfg.Debug); err != nil {
		return nil, fmt.Errorf("debug server: %w", err)
	}

	if cfg.RealtimeEnabled() {
		// Naming the STT/LLM/TTS providers here would be actively
		// misleading: in realtime mode none of them are constructed.
		log.Printf("Provider — speech-to-speech: %s (model: %s, voice: %s)",
			cfg.Realtime.Provider, cfg.Grok.Model, cfg.Grok.Voice)
	} else {
		log.Printf("Providers — STT: %s, LLM: %s, TTS: %s", cfg.STT.Provider, cfg.LLM.Provider, cfg.TTS.Provider)
	}

	// Initialize plugin manager. Settings go in before discovery, since each
	// plugin is handed its own table from config.toml during the handshake.
	s.plugins = plugin.NewManager(cfg.Plugins.Directory)
	s.plugins.SetPluginSettings(pluginSettings(cfg))
	if err := s.plugins.LoadAll(context.Background()); err != nil {
		log.Printf("Warning: plugin loading: %v", err)
	}

	// Initialize RAG client (nil if disabled)
	ragClient, err := rag.NewClient(cfg)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("rag: %w", err)
	}
	if ragClient != nil {
		log.Printf("RAG enabled — provider: %s", cfg.RAG.Provider)
	}

	// Start built-in STUN/TURN server when public_ip and turn_secret are set.
	if cfg.Server.PublicIP != "" && cfg.Server.TurnSecret != "" {
		turnSrv, err := turnserver.Start(cfg.Server.PublicIP, cfg.Server.TurnSecret)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("turn server: %w", err)
		}
		s.turn = turnSrv
	} else {
		// Peers fall back to the public STUN server. Learning our public
		// address now lets the first LAN caller skip waiting on it.
		peer.WarmReflexiveAddress(peer.DefaultSTUNURL)
	}

	s.sessions = session.NewManager(cfg, s.plugins, ragClient)
	s.sessions.SetHooks(hooks)
	if err := s.startMetrics(cfg.Metrics.Bind); err != nil {
		s.Close()
		return nil, fmt.Errorf("metrics server: %w", err)
	}

	whipHandler := signaling.NewWHIPHandler(s.sessions)
	if cfg.Server.JWTSecret != "" {
		log.Println("JWT authentication enabled for /whip")
		whipHandler = jwtWithMetrics(cfg.Server.JWTSecret, whipHandler, s.sessions.Metrics)
	}

	var issueToken http.HandlerFunc
	if cfg.Server.JWTSecret != "" {
		issueToken = tokenHandler(cfg.Server.JWTSecret, cfg.Server.APIKey)
	}

	health := newHealthHandler(cfg, s.started, s.sessions.Count)
	mux := newPublicMux(whipHandler, issueToken, health, versionHandler(s.build))
	if opts.Routes != nil {
		opts.Routes(mux)
	}

	s.http = &http.Server{
		Addr:    ":" + cfg.Server.Port,
		Handler: corsMiddleware(mux),
	}
	return s, nil
}

// Config returns the configuration the server was built with. A Resolve hook
// starts from it, usually through Overlay.
func (s *Server) Config() *Config { return s.cfg }

// Sessions returns the number of live sessions.
func (s *Server) Sessions() int { return s.sessions.Count() }

// Handler returns the public HTTP handler, for a caller that wants to serve
// it on a listener of its own in place of Run.
func (s *Server) Handler() http.Handler { return s.http.Handler }

// Run serves until ctx is cancelled, then shuts down: plugins, sessions, and
// the HTTP server with a five second grace. It returns early if the public
// port cannot be served.
func (s *Server) Run(ctx context.Context) error {
	// Sessions are only removed explicitly by DELETE, which a client that
	// dropped off the network can never send. The reaper collects those.
	reapCtx, stopReaper := context.WithCancel(ctx)
	defer stopReaper()
	s.sessions.StartReaper(reapCtx)

	failed := make(chan error, 1)
	go func() {
		log.Printf("Voice agent server listening on :%s", s.cfg.Server.Port)
		if err := s.http.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			failed <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		log.Println("Shutting down...")
	case err := <-failed:
		runErr = fmt.Errorf("server error: %w", err)
	}

	s.Close()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.http.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP shutdown error: %v", err)
	}
	log.Println("Server stopped")
	return runErr
}

// Close stops everything New started and ends every live session. Run calls
// it, so it is only needed for a Server that was built and never run. Safe to
// call more than once.
func (s *Server) Close() {
	// First, and outside any graceful budget: see stopDebugServer.
	if s.metrics != nil {
		_ = s.metrics.Close()
		s.metrics = nil
	}
	stopDebugServer(s.debug)
	s.debug = nil

	// Plugins before sessions: a plugin that supervises children of its own —
	// the Codex App Server, say — must take them with it, and a caller's
	// force-exit timer may be only seconds away.
	if s.plugins != nil {
		s.plugins.Close()
	}
	if s.sessions != nil {
		s.sessions.CloseAll()
	}
	if s.turn != nil {
		_ = s.turn.Close()
		s.turn = nil
	}
	// After CloseAll, which is what produces the last end events.
	s.events.drain(3 * time.Second)
}

func newPublicMux(whipHandler, issueToken http.HandlerFunc, health, version http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/whip", whipHandler)
	mux.HandleFunc("/whip/", whipHandler)
	mux.Handle("/health", health)
	mux.Handle("/version", version)
	if issueToken != nil {
		mux.HandleFunc("/token", issueToken)
	}
	return mux
}

func newDebugMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

func startDebugServer(cfg config.DebugConfig) (*http.Server, error) {
	if cfg.Bind == "" {
		if cfg.BlockProfileRate != 0 || cfg.MutexProfileFraction != 0 {
			log.Printf("Warning: debug profiling rates are ignored because debug.bind is empty")
		}
		return nil, nil
	}
	if cfg.BlockProfileRate < 0 {
		return nil, fmt.Errorf("block_profile_rate must not be negative")
	}
	if cfg.MutexProfileFraction < 0 {
		return nil, fmt.Errorf("mutex_profile_fraction must not be negative")
	}

	if !cfg.AllowPublic {
		if err := checkLoopbackBind(cfg.Bind); err != nil {
			return nil, err
		}
	}

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", cfg.Bind)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", cfg.Bind, err)
	}
	if !cfg.AllowPublic {
		// Backstop: a hostname can resolve differently between
		// checkLoopbackBind and the bind itself.
		addr, ok := listener.Addr().(*net.TCPAddr)
		if !ok || !addr.IP.IsLoopback() {
			_ = listener.Close()
			return nil, fmt.Errorf("bind %q resolves to a non-loopback address; set debug.allow_public = true to acknowledge public pprof exposure", cfg.Bind)
		}
	}

	runtime.SetBlockProfileRate(cfg.BlockProfileRate)
	runtime.SetMutexProfileFraction(cfg.MutexProfileFraction)

	srv := &http.Server{
		Addr:              listener.Addr().String(),
		Handler:           newDebugMux(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go serveDebug(srv, listener)
	return srv, nil
}

// checkLoopbackBind rejects a non-loopback debug bind before any socket is
// opened.
//
// Checking only after net.Listen meant "0.0.0.0:6060" was really bound, and
// accepting into the backlog, for the moment before the check closed it. Not
// an exposure, since Serve never started, but a public port should not be
// claimed at all, and ":6060" deserves a clearer error than "resolves to a
// non-loopback address". A hostname must resolve to loopback addresses only.
func checkLoopbackBind(bind string) error {
	host, _, err := net.SplitHostPort(bind)
	if err != nil {
		return fmt.Errorf("debug.bind %q: %w", bind, err)
	}
	if host == "" {
		return fmt.Errorf("bind %q listens on every interface; use 127.0.0.1 or set debug.allow_public = true to acknowledge public pprof exposure", bind)
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else if ips, err = net.DefaultResolver.LookupIP(context.Background(), "ip", host); err != nil {
		return fmt.Errorf("debug.bind %q: %w", bind, err)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return fmt.Errorf("bind %q resolves to a non-loopback address; set debug.allow_public = true to acknowledge public pprof exposure", bind)
		}
	}
	return nil
}

// serveDebug runs the pprof listener until it stops.
//
// A failure here must not end the process. pprof is opt-in and optional; the
// media pipeline is neither. log.Fatalf would be os.Exit(1), skipping
// sm.CloseAll() and both graceful shutdowns in main, so an accept error on a
// profiling socket would drop every live WebRTC call with no cleanup. The main
// HTTP server keeps log.Fatalf because the process genuinely cannot do its job
// without that listener; this one it can.
//
// Separate from the goroutine literal so a test can prove it returns.
func serveDebug(srv *http.Server, listener net.Listener) {
	log.Printf("Debug pprof server listening on %s", srv.Addr)
	if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Printf("debug server error: %v; continuing without pprof", err)
	}
}

// stopDebugServer closes the pprof listener and every connection on it.
//
// Close, not Shutdown. Shutdown waits for in-flight requests, and a pprof
// request can be a CPU profile or trace that runs for as many seconds as the
// caller asked. Sharing main's five-second shutdown context, one in-flight
// profile ran that context out: every such shutdown took the full five
// seconds, logged a debug shutdown error, and finished in a race with the
// force-exit watchdog, which is armed for the same five seconds and exits 1
// if it wins. A profile cut short by a server that is going away is worth
// nothing, so the debug server takes no part in the graceful budget. Closing
// the connection cancels the request context, which ends pprof's wait and
// releases the CPU profiler.
func stopDebugServer(srv *http.Server) {
	if srv == nil {
		return
	}
	if err := srv.Close(); err != nil {
		log.Printf("debug HTTP close error: %v", err)
	}
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, If-Match")
		// A browser can only read response headers named here. Without the
		// resume pair a JS client cannot see its own resume token, which
		// silently reduces every drop to a fresh conversation.
		w.Header().Set("Access-Control-Expose-Headers", "Location, ETag, Accept-Patch, X-Resume-Token, X-Resume-Status")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// tokenHandler returns an HTTP handler that issues short-lived JWTs.
// Clients call POST /token to get a token before connecting to /whip.
// If apiKey is non-empty, the request must include a matching
// Authorization: Bearer <apiKey> header.
//
// The body may carry {"resource_id": "..."} to bind the token to a caller.
// It is minted here rather than accepted at /whip because this endpoint is
// called by a backend holding the API key, which already knows who its user is.
//
// "max_session_ms" and "single_use" let that backend meter what it hands out:
// a session that ends on time, and a token that opens one session only.
func tokenHandler(secret, apiKey string) http.HandlerFunc {
	secretBytes := []byte(secret)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Validate API key if configured.
		if apiKey != "" {
			auth := r.Header.Get("Authorization")
			if auth == "" || !strings.HasPrefix(auth, "Bearer ") || strings.TrimPrefix(auth, "Bearer ") != apiKey {
				http.Error(w, "invalid api key", http.StatusUnauthorized)
				return
			}
		}

		// Most callers want a plain anonymous token and send no body, so a
		// missing or unparseable one is not an error.
		var body struct {
			ResourceID   string `json:"resource_id"`
			MaxSessionMs int64  `json:"max_session_ms"`
			SingleUse    bool   `json:"single_use"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		}

		now := time.Now()
		claims := jwt.MapClaims{
			"iat": now.Unix(),
			"exp": now.Add(1 * time.Hour).Unix(),
		}
		if resourceID := strings.TrimSpace(body.ResourceID); resourceID != "" {
			claims["sub"] = resourceID
		}
		if body.MaxSessionMs > 0 {
			claims[claimMaxSessionMs] = body.MaxSessionMs
		}
		if body.SingleUse {
			claims[claimSingleUse] = true
			claims["jti"] = uuid.NewString()
		}
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)

		signed, err := token.SignedString(secretBytes)
		if err != nil {
			http.Error(w, "failed to sign token", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		// A failure here is the client hanging up mid-response.
		_ = json.NewEncoder(w).Encode(map[string]string{"token": signed})
	}
}

const (
	claimMaxSessionMs = "max_session_ms"
	claimSingleUse    = "single_use"
)

// grantFrom reads the session limits a verified token carries.
//
// A "jti" alone does not make a token single-use. Plenty of JWT libraries add
// one to every token, and a deployment signing its own would find its tokens
// had quietly stopped working for a second call.
func grantFrom(token *jwt.Token) signaling.TokenGrant {
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return signaling.TokenGrant{}
	}

	var grant signaling.TokenGrant
	// encoding/json decodes every number into a float64.
	if ms, ok := claims[claimMaxSessionMs].(float64); ok && ms > 0 {
		grant.MaxSession = time.Duration(ms) * time.Millisecond
	}
	if once, _ := claims[claimSingleUse].(bool); once {
		if id, _ := claims["jti"].(string); id != "" {
			grant.ID = id
			if exp, err := claims.GetExpirationTime(); err == nil && exp != nil {
				grant.Expires = exp.Time
			}
		}
	}
	return grant
}

// jwtMiddleware validates a Bearer token in the Authorization header using
// HMAC-SHA256. It wraps a handler and rejects requests with missing or
// invalid tokens with 401 Unauthorized.
//
// A "sub" claim is passed through to the handler as the caller identity, read
// only after the signature checks out.
func jwtMiddleware(secret string, next http.HandlerFunc) http.HandlerFunc {
	return jwtWithMetrics(secret, next, metrics.Sink{})
}

func jwtWithMetrics(secret string, next http.HandlerFunc, sink metrics.Sink) http.HandlerFunc {
	secretBytes := []byte(secret)
	return func(w http.ResponseWriter, r *http.Request) {
		// Allow CORS preflight through without auth.
		if r.Method == http.MethodOptions {
			next(w, r)
			return
		}

		auth := r.Header.Get("Authorization")
		if auth == "" || !strings.HasPrefix(auth, "Bearer ") {
			if r.Method == http.MethodPost {
				sink.WHIP("unauthorized")
			}
			http.Error(w, "missing or malformed Authorization header", http.StatusUnauthorized)
			return
		}

		tokenStr := strings.TrimPrefix(auth, "Bearer ")
		token, err := jwt.Parse(tokenStr, func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, jwt.ErrSignatureInvalid
			}
			return secretBytes, nil
		})
		if err != nil {
			if r.Method == http.MethodPost {
				sink.WHIP("unauthorized")
			}
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}

		if subject, err := token.Claims.GetSubject(); err == nil && subject != "" {
			r = r.WithContext(signaling.WithResourceID(r.Context(), subject))
		}
		r = r.WithContext(signaling.WithTokenGrant(r.Context(), grantFrom(token)))
		if claims, ok := token.Claims.(jwt.MapClaims); ok {
			r = r.WithContext(signaling.WithClaims(r.Context(), claims))
		}

		next(w, r)
	}
}

// pluginSettings is what each plugin is handed at startup.
//
// It folds the [display], [github] and [codex] sections into the settings for
// the plugins those features moved into, so a deployment that configured them
// before they left the binary keeps working without being edited. An explicit
// [plugins.config.<name>] always wins, so the new form is available to anyone
// who wants it.
func pluginSettings(cfg *config.Config) map[string]map[string]any {
	settings := map[string]map[string]any{}
	for name, table := range cfg.Plugins.Config {
		settings[name] = table
	}
	withLegacyDisplaySettings(cfg, settings)
	withLegacyDeveloperSettings(cfg, settings)
	return settings
}

// withLegacyDisplaySettings maps the [display] section onto the projector
// plugin named by display.plugin.
func withLegacyDisplaySettings(cfg *config.Config, settings map[string]map[string]any) {

	name := cfg.Display.Plugin
	if name == "" {
		name = "display-projector"
	}
	if _, explicit := settings[name]; explicit {
		return
	}

	legacy := map[string]any{"enabled": cfg.Display.Enabled}
	if cfg.Display.Projector.TimeoutMs > 0 {
		legacy["timeout_ms"] = cfg.Display.Projector.TimeoutMs
	}
	if cfg.Display.Projector.FastPathMaxChars > 0 {
		legacy["fast_path_max_chars"] = cfg.Display.Projector.FastPathMaxChars
	}
	settings[name] = legacy
}

// withLegacyDeveloperSettings maps the [github] and [codex] sections onto the
// plugins those features became.
//
// They are two plugins now, enabled independently, which is what the two
// sections already described: GitHub without Codex was always a supported
// combination and stays one.
func withLegacyDeveloperSettings(cfg *config.Config, settings map[string]map[string]any) {
	if _, explicit := settings["github"]; !explicit && cfg.GitHub.Enabled {
		settings["github"] = map[string]any{
			"enabled":          true,
			"app_id":           cfg.GitHub.AppID,
			"installation_id":  cfg.GitHub.InstallationID,
			"private_key_path": cfg.GitHub.PrivateKeyPath,
			"repositories":     cfg.GitHub.Repositories,
			"api_base_url":     cfg.GitHub.APIBaseURL,
		}
	}

	if _, explicit := settings["codex"]; !explicit && cfg.Codex.Enabled {
		settings["codex"] = map[string]any{
			"enabled":         true,
			"binary":          cfg.Codex.Binary,
			"model_provider":  cfg.Codex.ModelProvider,
			"model":           cfg.Codex.Model,
			"workspace_root":  cfg.Codex.WorkspaceRoot,
			"turn_timeout_ms": cfg.Codex.TurnTimeoutMs,
			"network_access":  cfg.Codex.NetworkAccess,
			"config":          cfg.Codex.Config,
		}
	}
}
