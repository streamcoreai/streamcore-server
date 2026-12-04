package streamcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/signaling"
)

// mintToken drives tokenHandler and returns the signed JWT it issued.
func mintToken(t *testing.T, secret, apiKey, body string) string {
	t.Helper()

	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(http.MethodPost, "/token", reader)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	rec := httptest.NewRecorder()
	tokenHandler(secret, apiKey)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("token request: status %d, body %q", rec.Code, rec.Body.String())
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	return out.Token
}

// resourceSeenBy runs a token through jwtMiddleware and reports what the
// wrapped handler saw.
func resourceSeenBy(t *testing.T, secret, token string) string {
	t.Helper()

	var seen string
	req := httptest.NewRequest(http.MethodPost, "/whip", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	jwtMiddleware(secret, func(w http.ResponseWriter, r *http.Request) {
		seen = signaling.ResourceIDFromContext(r.Context())
	})(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("middleware rejected a token it minted: status %d", rec.Code)
	}
	return seen
}

func TestTokenCarriesTheRequestedResourceID(t *testing.T) {
	const secret = "test-secret"

	token := mintToken(t, secret, "", `{"resource_id":"user_8891"}`)
	if got := resourceSeenBy(t, secret, token); got != "user_8891" {
		t.Fatalf("resource id = %q, want user_8891", got)
	}
}

// The common case — the SDKs send no body at all.
func TestTokenWithoutAResourceIDYieldsNoIdentity(t *testing.T) {
	const secret = "test-secret"

	for _, body := range []string{"", "{}", "not json at all"} {
		token := mintToken(t, secret, "", body)
		if got := resourceSeenBy(t, secret, token); got != "" {
			t.Fatalf("body %q: resource id = %q, want empty", body, got)
		}
	}
}

// A whitespace-only resource_id would otherwise be forwarded as if it
// identified someone.
func TestBlankResourceIDIsNotMintedAsAClaim(t *testing.T) {
	const secret = "test-secret"

	token := mintToken(t, secret, "", `{"resource_id":"   "}`)
	if got := resourceSeenBy(t, secret, token); got != "" {
		t.Fatalf("resource id = %q, want empty", got)
	}
}

// Wrong signature: reject the token instead of reading its claims.
func TestForgedTokenIsRejectedBeforeItsClaimsAreRead(t *testing.T) {
	forged := mintToken(t, "attacker-secret", "", `{"resource_id":"admin"}`)

	var reached bool
	req := httptest.NewRequest(http.MethodPost, "/whip", nil)
	req.Header.Set("Authorization", "Bearer "+forged)
	rec := httptest.NewRecorder()
	jwtMiddleware("real-secret", func(w http.ResponseWriter, r *http.Request) {
		reached = true
	})(rec, req)

	if reached {
		t.Fatal("a token signed with the wrong secret reached the handler")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

// grantSeenBy runs a token through jwtMiddleware and reports the session
// limits the wrapped handler saw.
func grantSeenBy(t *testing.T, secret, token string) signaling.TokenGrant {
	t.Helper()

	var seen signaling.TokenGrant
	req := httptest.NewRequest(http.MethodPost, "/whip", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	jwtMiddleware(secret, func(w http.ResponseWriter, r *http.Request) {
		seen = signaling.TokenGrantFromContext(r.Context())
	})(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("middleware rejected a token it minted: status %d", rec.Code)
	}
	return seen
}

func TestTokenCarriesTheRequestedSessionLimit(t *testing.T) {
	const secret = "test-secret"

	token := mintToken(t, secret, "", `{"max_session_ms":180000}`)
	grant := grantSeenBy(t, secret, token)
	if grant.MaxSession != 3*time.Minute {
		t.Fatalf("max session = %s, want 3m0s", grant.MaxSession)
	}
	if grant.ID != "" {
		t.Fatalf("token id = %q, want empty: single_use was not requested", grant.ID)
	}
}

func TestSingleUseTokensEachGetTheirOwnID(t *testing.T) {
	const secret = "test-secret"

	first := grantSeenBy(t, secret, mintToken(t, secret, "", `{"single_use":true}`))
	second := grantSeenBy(t, secret, mintToken(t, secret, "", `{"single_use":true}`))
	if first.ID == "" || second.ID == "" {
		t.Fatalf("single-use token ids = %q, %q, want both set", first.ID, second.ID)
	}
	if first.ID == second.ID {
		t.Fatal("two single-use tokens share an id, so the second could never connect")
	}
	if until := time.Until(first.Expires); until < 59*time.Minute || until > time.Hour {
		t.Fatalf("grant expires in %s, want the token's own hour", until)
	}
}

// What every token minted before these options looks like.
func TestPlainTokenCarriesNoGrant(t *testing.T) {
	const secret = "test-secret"

	for _, body := range []string{"", "{}", `{"resource_id":"user_8891"}`, `{"max_session_ms":-5,"single_use":false}`} {
		grant := grantSeenBy(t, secret, mintToken(t, secret, "", body))
		if grant != (signaling.TokenGrant{}) {
			t.Fatalf("body %q: grant = %+v, want none", body, grant)
		}
	}
}

// A deployment that signs its own tokens with a library that stamps a jti on
// each one must keep being able to reuse them.
func TestJTIAloneDoesNotMakeATokenSingleUse(t *testing.T) {
	const secret = "test-secret"

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"exp": time.Now().Add(time.Hour).Unix(),
		"jti": "library-generated-id",
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	if grant := grantSeenBy(t, secret, signed); grant.ID != "" {
		t.Fatalf("token id = %q, want empty", grant.ID)
	}
}

// With an api_key configured, you need it to mint anything at all.
func TestResourceIDCannotBeMintedWithoutTheAPIKey(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(`{"resource_id":"user_8891"}`))
	rec := httptest.NewRecorder()
	tokenHandler("test-secret", "the-api-key")(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestPublicMuxDoesNotServePprof(t *testing.T) {
	mux := newTestPublicMux()
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	rec := httptest.NewRecorder()

	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestDebugServerServesPprofOnLoopback(t *testing.T) {
	srv, err := startDebugServer(config.DebugConfig{Bind: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("startDebugServer: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown debug server: %v", err)
		}
	})

	// A client with a timeout, so a regression fails here instead of hanging
	// until the go test deadline.
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + srv.Addr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET pprof index: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestDebugServerWarnsWhenProfilingRatesAreIgnored(t *testing.T) {
	var logs bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousWriter) })

	srv, err := startDebugServer(config.DebugConfig{BlockProfileRate: 1})
	if err != nil || srv != nil {
		t.Fatalf("startDebugServer = (%v, %v), want (nil, nil)", srv, err)
	}
	if !strings.Contains(logs.String(), "debug.bind is empty") {
		t.Fatalf("log = %q, want ignored profiling settings warning", logs.String())
	}
}

func TestDebugMuxRegistersEveryPprofRoute(t *testing.T) {
	mux := newDebugMux()
	tests := []struct {
		path        string
		wantPattern string
	}{
		{path: "/debug/pprof/", wantPattern: "/debug/pprof/"},
		{path: "/debug/pprof/goroutine", wantPattern: "/debug/pprof/"},
		{path: "/debug/pprof/cmdline", wantPattern: "/debug/pprof/cmdline"},
		{path: "/debug/pprof/profile", wantPattern: "/debug/pprof/profile"},
		{path: "/debug/pprof/symbol", wantPattern: "/debug/pprof/symbol"},
		{path: "/debug/pprof/trace", wantPattern: "/debug/pprof/trace"},
		{path: "/unrelated", wantPattern: ""},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			_, pattern := mux.Handler(req)
			if pattern != tt.wantPattern {
				t.Fatalf("pattern = %q, want %q", pattern, tt.wantPattern)
			}
		})
	}
}

func TestDebugServerDoesNotServeDefaultMuxHandlers(t *testing.T) {
	previousDefaultMux := http.DefaultServeMux
	http.DefaultServeMux = http.NewServeMux()
	t.Cleanup(func() {
		http.DefaultServeMux = previousDefaultMux
	})
	http.HandleFunc("/unrelated-default-handler", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	srv, err := startDebugServer(config.DebugConfig{Bind: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("startDebugServer: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown debug server: %v", err)
		}
	})

	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + srv.Addr + "/unrelated-default-handler")
	if err != nil {
		t.Fatalf("GET unrelated default handler: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestDebugServerRejectsPublicBindWithoutAcknowledgement(t *testing.T) {
	_, err := startDebugServer(config.DebugConfig{Bind: "0.0.0.0:0"})
	if err == nil {
		t.Fatal("public debug bind was accepted without allow_public")
	}
	if !strings.Contains(err.Error(), "debug.allow_public = true") {
		t.Fatalf("error = %q, want allow_public guidance", err)
	}
}

// The loopback check runs before the port is claimed (#64 item 5).
//
// The public port is taken first by the test itself. A server that binds
// before checking fails with "address already in use"; one that checks first
// never touches the socket and reports the allow_public guidance instead.
func TestDebugServerRejectsPublicBindBeforeListening(t *testing.T) {
	held, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("hold a public port: %v", err)
	}
	defer held.Close()

	_, err = startDebugServer(config.DebugConfig{Bind: held.Addr().String()})
	if err == nil {
		t.Fatal("public debug bind was accepted without allow_public")
	}
	if !strings.Contains(err.Error(), "debug.allow_public = true") {
		t.Fatalf("error = %q; want the allow_public guidance, not a listen error", err)
	}
}

func TestDebugServerNamesAnAllInterfacesBind(t *testing.T) {
	_, err := startDebugServer(config.DebugConfig{Bind: ":0"})
	if err == nil {
		t.Fatal(`":0" was accepted without allow_public`)
	}
	if !strings.Contains(err.Error(), "every interface") {
		t.Fatalf("error = %q, want it to say the bind covers every interface", err)
	}
}

func TestDebugServerIsOffWhenBindIsEmpty(t *testing.T) {
	// main's `if debugSrv != nil` shutdown path depends on this exact pair.
	srv, err := startDebugServer(config.DebugConfig{})
	if srv != nil || err != nil {
		t.Fatalf("startDebugServer = (%v, %v), want (nil, nil)", srv, err)
	}
}

func TestDebugServerRejectsNegativeProfilingRates(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.DebugConfig
		want string
	}{
		{"block", config.DebugConfig{Bind: "127.0.0.1:0", BlockProfileRate: -1}, "block_profile_rate"},
		{"mutex", config.DebugConfig{Bind: "127.0.0.1:0", MutexProfileFraction: -1}, "mutex_profile_fraction"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := startDebugServer(tc.cfg)
			if err == nil {
				srv.Close()
				t.Fatal("negative profiling rate was accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to name %s", err, tc.want)
			}
		})
	}
}

func TestDebugServerAcceptsPublicBindWhenAcknowledged(t *testing.T) {
	srv, err := startDebugServer(config.DebugConfig{Bind: "0.0.0.0:0", AllowPublic: true})
	if err != nil {
		t.Fatalf("startDebugServer with allow_public: %v", err)
	}
	defer srv.Close()

	addr, err := net.ResolveTCPAddr("tcp", srv.Addr)
	if err != nil {
		t.Fatalf("resolve %q: %v", srv.Addr, err)
	}
	if !addr.IP.IsUnspecified() {
		t.Fatalf("bound %s, want the unspecified (all interfaces) address the config asked for", srv.Addr)
	}
}

func TestDebugServerRejectsAMalformedBind(t *testing.T) {
	_, err := startDebugServer(config.DebugConfig{Bind: "6060"})
	if err == nil || !strings.Contains(err.Error(), "debug.bind") {
		t.Fatalf("error = %v, want a debug.bind parse error", err)
	}
}

func TestDebugServerAcceptsLoopbackBinds(t *testing.T) {
	for _, bind := range []string{"127.0.0.1:0", "[::1]:0", "localhost:0"} {
		t.Run(bind, func(t *testing.T) {
			if bind == "[::1]:0" {
				if l, err := net.Listen("tcp", bind); err != nil {
					t.Skipf("no IPv6 loopback here: %v", err)
				} else {
					l.Close()
				}
			}
			srv, err := startDebugServer(config.DebugConfig{Bind: bind})
			if err != nil {
				t.Fatalf("startDebugServer(%q): %v", bind, err)
			}
			srv.Close()
		})
	}
}

// failingListener returns a permanent Accept error, the shape of a listener
// that has died under a running server. net/http retries temporary errors, so
// a plain error is what actually terminates Serve.
type failingListener struct {
	addr net.Addr
	err  error
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingListener) Close() error              { return nil }
func (l *failingListener) Addr() net.Addr            { return l.addr }

// A dead pprof listener must not take the process down with it.
//
// This is the whole point of the change: log.Fatalf is os.Exit(1), which skips
// sm.CloseAll() and both graceful shutdowns, so an accept error on an optional
// profiling socket would drop every live WebRTC call. The assertion is that
// serveDebug *returns* — under the old code this test does not fail, it kills
// the test binary, which is exactly the failure mode being fixed.
func TestServeDebugSurvivesAFailedListener(t *testing.T) {
	addr, err := net.ResolveTCPAddr("tcp", "127.0.0.1:6060")
	if err != nil {
		t.Fatalf("resolve addr: %v", err)
	}
	srv := &http.Server{Addr: addr.String(), Handler: newDebugMux()}
	listener := &failingListener{addr: addr, err: errors.New("accept: bad file descriptor")}

	done := make(chan struct{})
	go func() {
		defer close(done)
		serveDebug(srv, listener)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serveDebug did not return after a permanent Accept error")
	}
}

// The main pipeline keeps serving after pprof dies.
//
// The previous test proves serveDebug returns; on its own that is satisfied by
// a serveDebug nobody calls. This one drives the real startDebugServer path,
// kills the pprof listener underneath it, and then requires the public mux to
// still answer /health — the observable claim an operator cares about.
func TestPublicMuxStillServesAfterTheDebugListenerDies(t *testing.T) {
	debugSrv, err := startDebugServer(config.DebugConfig{Bind: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("startDebugServer: %v", err)
	}
	if debugSrv == nil {
		t.Fatal("startDebugServer returned no server for a non-empty bind")
	}

	public := httptest.NewServer(newTestPublicMux())
	t.Cleanup(public.Close)

	// Close the debug server out from under its own Serve loop. Serve then
	// returns ErrServerClosed, the same return path a fatal accept error takes.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := debugSrv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown debug server: %v", err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(public.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health after the debug listener stopped: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// Shutdown must not wait on a pprof request.
//
// A CPU profile holds its request open for as many seconds as the caller asked.
// The test asks for 30 and requires stopDebugServer to return in well under the
// five seconds main gives the whole shutdown, and the profile request to end
// with it. Waiting on the CPU profiler itself makes "the profile is in flight"
// a fact rather than a sleep: StartCPUProfile fails while the handler holds it.
// That probe briefly holds the profiler too, so a request that lands inside it
// is refused with a 500 and simply asked again.
func TestStopDebugServerDoesNotWaitForAnInFlightProfile(t *testing.T) {
	srv, err := startDebugServer(config.DebugConfig{Bind: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("startDebugServer: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	profileDone := make(chan struct{})
	go func() {
		defer close(profileDone)
		client := &http.Client{Timeout: 40 * time.Second}
		for {
			resp, err := client.Get("http://" + srv.Addr + "/debug/pprof/profile?seconds=30")
			if err != nil {
				return // the debug server closed the connection
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	waitForCPUProfiler(t, true)

	start := time.Now()
	stopDebugServer(srv)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stopDebugServer took %v with a profile in flight; want under 1s", elapsed)
	}

	select {
	case <-profileDone:
	case <-time.After(5 * time.Second):
		t.Fatal("profile request still open after the debug server stopped")
	}
	// The handler must also let go of the profiler, or the next profile fails.
	waitForCPUProfiler(t, false)
}

func TestStopDebugServerAcceptsNil(t *testing.T) {
	stopDebugServer(nil)
}

// waitForCPUProfiler waits until the process-wide CPU profiler is held by
// someone else (busy) or is free again (!busy).
func waitForCPUProfiler(t *testing.T, busy bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := pprof.StartCPUProfile(io.Discard); err != nil {
			if busy {
				return
			}
		} else {
			pprof.StopCPUProfile()
			if !busy {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("CPU profiler busy=%v never observed", busy)
}

// Display projection moved out of the binary into a plugin. A deployment that
// configured it through [display] must keep working without being edited.
func TestLegacyDisplayConfigReachesTheProjectorPlugin(t *testing.T) {
	cfg := &config.Config{}
	cfg.Display.Enabled = true
	cfg.Display.Plugin = "display-projector"
	cfg.Display.Projector.TimeoutMs = 2500
	cfg.Display.Projector.FastPathMaxChars = 60

	settings := pluginSettings(cfg)["display-projector"]
	if settings["enabled"] != true {
		t.Errorf("enabled = %v", settings["enabled"])
	}
	if settings["timeout_ms"] != 2500 {
		t.Errorf("timeout_ms = %v", settings["timeout_ms"])
	}
	if settings["fast_path_max_chars"] != 60 {
		t.Errorf("fast_path_max_chars = %v", settings["fast_path_max_chars"])
	}
}

// A deployment that never asked for projection must not get it, which is what
// keeps the plugin dormant even though it ships in the repo.
func TestProjectorStaysOffWhenDisplayWasNeverEnabled(t *testing.T) {
	cfg := &config.Config{}
	settings := pluginSettings(cfg)["display-projector"]
	if settings["enabled"] != false {
		t.Errorf("enabled = %v, want false", settings["enabled"])
	}
}

// The new form wins, so nobody is stuck with the legacy section once they move.
func TestExplicitPluginConfigOverridesLegacyDisplaySection(t *testing.T) {
	cfg := &config.Config{}
	cfg.Display.Enabled = false
	cfg.Plugins.Config = map[string]map[string]any{
		"display-projector": {"enabled": true, "fast_path_max_chars": 120},
	}

	settings := pluginSettings(cfg)["display-projector"]
	if settings["enabled"] != true || settings["fast_path_max_chars"] != 120 {
		t.Errorf("settings = %+v", settings)
	}
}

// display.plugin names which plugin receives the section, so an operator who
// wrote their own projector still has it configured.
func TestLegacyDisplaySectionFollowsDisplayPlugin(t *testing.T) {
	cfg := &config.Config{}
	cfg.Display.Enabled = true
	cfg.Display.Plugin = "my-projector"

	settings := pluginSettings(cfg)
	if _, ok := settings["my-projector"]; !ok {
		t.Fatalf("settings = %+v", settings)
	}
	if _, ok := settings["display-projector"]; ok {
		t.Errorf("configured a plugin the operator did not name: %+v", settings)
	}
}

// The developer agent moved out of the binary into a plugin. A deployment that
// configured it through [github] and [codex] must keep working unedited.
func TestLegacyDeveloperConfigReachesThePlugin(t *testing.T) {
	cfg := &config.Config{}
	cfg.GitHub.Enabled = true
	cfg.GitHub.AppID = "Iv1.abc"
	cfg.GitHub.Repositories = []string{"acme/api"}
	cfg.Codex.Enabled = true
	cfg.Codex.Model = "gpt-5.6-terra"
	cfg.Codex.TurnTimeoutMs = 600000

	settings := pluginSettings(cfg)

	gh := settings["github"]
	if gh["enabled"] != true || gh["app_id"] != "Iv1.abc" {
		t.Errorf("github settings = %+v", gh)
	}
	codex := settings["codex"]
	if codex["enabled"] != true || codex["model"] != "gpt-5.6-terra" {
		t.Errorf("codex settings = %+v", codex)
	}
}

// GitHub without Codex was a supported combination and has to stay one. They
// are separate plugins now, so enabling one must not drag in the other.
func TestGitHubAloneDoesNotEnableCodex(t *testing.T) {
	cfg := &config.Config{}
	cfg.GitHub.Enabled = true

	settings := pluginSettings(cfg)
	if settings["github"]["enabled"] != true {
		t.Fatalf("github not enabled: %+v", settings["github"])
	}
	if _, present := settings["codex"]; present {
		t.Errorf("codex was configured without being asked for: %+v", settings["codex"])
	}
}

// A deployment that asked for neither must not get either.
func TestDeveloperPluginsStayOffWhenNeitherWasEnabled(t *testing.T) {
	settings := pluginSettings(&config.Config{})
	for _, name := range []string{"github", "codex"} {
		if configured, ok := settings[name]; ok {
			t.Errorf("%s configured unasked: %+v", name, configured)
		}
	}
}
