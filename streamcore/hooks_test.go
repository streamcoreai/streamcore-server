package streamcore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/session"
)

func hookConfig(sessionURL, eventsURL string) *Config {
	// Loaded, not built by hand: an overlay is validated like a config file,
	// and only a loaded config has the defaults that validation expects.
	cfg, err := LoadConfig("no-such-file.toml")
	if err != nil {
		panic(err)
	}
	cfg.OpenAI.SystemPrompt = "base prompt"
	cfg.Hooks.SessionURL = sessionURL
	cfg.Hooks.EventsURL = eventsURL
	cfg.Hooks.APIKey = "hook-key"
	cfg.Hooks.TimeoutMs = 500
	return cfg
}

// sessionHook serves reply to every request and keeps the last one it got.
func sessionHook(t *testing.T, status int, reply string) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	var last http.Request
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = *r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &last, &body
}

func resolveVia(t *testing.T, cfg *Config, req session.Request) (*session.Setup, error) {
	t.Helper()
	hooks, events, err := sessionHooks(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { events.drain(time.Second) })
	if hooks.Resolve == nil {
		t.Fatal("session_url is set but no resolver was installed")
	}
	return hooks.Resolve(context.Background(), req)
}

func TestSessionHookIsSentTheCallerAndTheKey(t *testing.T) {
	srv, got, body := sessionHook(t, 200, `{}`)
	_, err := resolveVia(t, hookConfig(srv.URL, ""), session.Request{
		ResourceID: "user-7",
		Claims:     map[string]any{"workspace": "acme"},
		Query:      map[string][]string{"agent": {"front-desk"}},
		ClientIP:   "198.51.100.4",
	})
	if err != nil {
		t.Fatal(err)
	}

	if got.Method != http.MethodPost || got.Header.Get("Authorization") != "Bearer hook-key" {
		t.Fatalf("request was %s with Authorization %q", got.Method, got.Header.Get("Authorization"))
	}
	var sent map[string]any
	if err := json.Unmarshal(*body, &sent); err != nil {
		t.Fatalf("body is not JSON: %s", *body)
	}
	if sent["resource_id"] != "user-7" || sent["client_ip"] != "198.51.100.4" ||
		sent["claims"].(map[string]any)["workspace"] != "acme" ||
		sent["query"].(map[string]any)["agent"].([]any)[0] != "front-desk" {
		t.Fatalf("body = %s", *body)
	}
}

func TestEmptyReplyRunsTheSessionAsConfigured(t *testing.T) {
	srv, _, _ := sessionHook(t, 200, `{}`)
	setup, err := resolveVia(t, hookConfig(srv.URL, ""), session.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if setup.Config != nil || setup.Plugins != nil || setup.MaxSession != 0 {
		t.Fatalf("an empty reply changed the session: %+v", setup)
	}
}

func TestReplyShapesTheSession(t *testing.T) {
	srv, _, _ := sessionHook(t, 200, `{
		"max_session_ms": 180000,
		"plugins": ["calendar"],
		"skills": [],
		"plugin_context": {"calendar": {"account": "acme"}},
		"metadata": {"workspace": "acme"},
		"config_toml": "[openai]\nsystem_prompt = \"You are the front desk.\""
	}`)
	cfg := hookConfig(srv.URL, "")
	setup, err := resolveVia(t, cfg, session.Request{})
	if err != nil {
		t.Fatal(err)
	}

	if setup.MaxSession != 3*time.Minute || len(setup.Plugins) != 1 || setup.Plugins[0] != "calendar" {
		t.Fatalf("setup = %+v", setup)
	}
	// An empty list is "none", which is not the same as leaving it out.
	if setup.Skills == nil || len(setup.Skills) != 0 {
		t.Fatalf("skills = %#v, want an empty non-nil list", setup.Skills)
	}
	if string(setup.PluginContext["calendar"]) != `{"account": "acme"}` || setup.Metadata["workspace"] != "acme" {
		t.Fatalf("context %s, metadata %v", setup.PluginContext["calendar"], setup.Metadata)
	}
	if setup.Config == nil || setup.Config.OpenAI.SystemPrompt != "You are the front desk." {
		t.Fatal("config_toml was not laid over the server's config")
	}
	if cfg.OpenAI.SystemPrompt != "base prompt" {
		t.Fatal("the overlay changed the server's own config")
	}
}

func TestReplyCanRefuse(t *testing.T) {
	srv, _, _ := sessionHook(t, 200, `{"allow": false, "status": 402, "message": "out of minutes"}`)
	_, err := resolveVia(t, hookConfig(srv.URL, ""), session.Request{})

	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Status != 402 || refusal.Message != "out of minutes" {
		t.Fatalf("err = %v, want a 402 refusal", err)
	}
}

func TestSessionHookFailuresAreNotRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		reply  string
	}{
		"error status": {500, `{}`},
		"not json":     {200, `<html>`},
		"bad overlay":  {200, `{"config_toml": "[openai]\nno_such_key = 1"}`},
		"unauthorised": {401, `{"allow": false, "message": "wrong key"}`},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := sessionHook(t, tt.status, tt.reply)
			setup, err := resolveVia(t, hookConfig(srv.URL, ""), session.Request{})
			if err == nil {
				t.Fatalf("a broken hook let the caller in: %+v", setup)
			}
			var refusal *Refusal
			if errors.As(err, &refusal) {
				t.Fatalf("a broken hook was reported as a refusal: %v", err)
			}
		})
	}
}

func TestSessionHookThatHangsFailsInsideTheTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)

	cfg := hookConfig(srv.URL, "")
	cfg.Hooks.TimeoutMs = 50
	started := time.Now()
	if _, err := resolveVia(t, cfg, session.Request{}); err == nil {
		t.Fatal("a hook that never answered let the caller in")
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("gave up after %s, want about 50ms", took)
	}
}

func TestResolveInCodeWinsOverTheURL(t *testing.T) {
	srv, _, body := sessionHook(t, 200, `{"allow": false}`)
	hooks, _, err := sessionHooks(hookConfig(srv.URL, ""), Options{
		Resolve: func(context.Context, SessionRequest) (*SessionSetup, error) {
			return &SessionSetup{Metadata: map[string]string{"from": "code"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	setup, err := hooks.Resolve(context.Background(), session.Request{})
	if err != nil || setup.Metadata["from"] != "code" {
		t.Fatalf("setup %+v, err %v", setup, err)
	}
	if len(*body) != 0 {
		t.Fatal("the URL was called although Resolve was set in code")
	}
}

func TestHookURLsMustBeHTTP(t *testing.T) {
	for _, bad := range []string{"ftp://example.com/hook", "example.com/hook", "http://"} {
		if _, _, err := sessionHooks(hookConfig(bad, ""), Options{}); err == nil {
			t.Fatalf("session_url %q was accepted", bad)
		}
		if _, _, err := sessionHooks(hookConfig("", bad), Options{}); err == nil {
			t.Fatalf("events_url %q was accepted", bad)
		}
	}
}

// eventLog collects what an events_url receives.
type eventLog struct {
	mu     sync.Mutex
	events []map[string]any
	fail   int // fail this many requests first
	keys   []string
}

func (l *eventLog) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.fail > 0 {
			l.fail--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var event map[string]any
		json.NewDecoder(r.Body).Decode(&event)
		l.events = append(l.events, event)
		l.keys = append(l.keys, r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (l *eventLog) all() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any(nil), l.events...)
}

func TestEventsArePostedInOrderAndCodeHearsThemToo(t *testing.T) {
	log := &eventLog{}
	var inCode []string
	hooks, events, err := sessionHooks(hookConfig("", log.server(t).URL), Options{
		OnSessionStart: func(info SessionInfo) { inCode = append(inCode, "start:"+info.ID) },
		OnSessionEnd:   func(info SessionInfo, stats SessionStats) { inCode = append(inCode, "end:"+stats.Reason) },
	})
	if err != nil {
		t.Fatal(err)
	}

	started := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	info := session.Info{ID: "s1", ResourceID: "user-7", Started: started, Metadata: map[string]string{"workspace": "acme"}}
	hooks.OnStart(info)
	hooks.OnEnd(info, session.Stats{Ended: started.Add(90 * time.Second), Duration: 90 * time.Second, Reason: EndHangup})
	events.drain(5 * time.Second)

	if strings.Join(inCode, " ") != "start:s1 end:hangup" {
		t.Fatalf("code heard %v", inCode)
	}
	got := log.all()
	if len(got) != 2 {
		t.Fatalf("events_url got %d events, want 2", len(got))
	}
	if got[0]["event"] != "session.started" || got[0]["session_id"] != "s1" || got[0]["resource_id"] != "user-7" {
		t.Fatalf("first event = %v", got[0])
	}
	if _, has := got[0]["duration_ms"]; has {
		t.Fatalf("a start event carries a duration: %v", got[0])
	}
	end := got[1]
	if end["event"] != "session.ended" || end["reason"] != "hangup" || end["duration_ms"] != float64(90000) ||
		end["started_at"] != "2026-12-05T10:00:00Z" || end["ended_at"] != "2026-12-05T10:01:30Z" ||
		end["metadata"].(map[string]any)["workspace"] != "acme" {
		t.Fatalf("end event = %v", end)
	}
	if log.keys[0] != "Bearer hook-key" {
		t.Fatalf("Authorization = %q", log.keys[0])
	}
}

func TestAFailedEventIsRetried(t *testing.T) {
	old := eventRetryDelays
	eventRetryDelays = []time.Duration{0, time.Millisecond, time.Millisecond}
	defer func() { eventRetryDelays = old }()

	log := &eventLog{fail: 2}
	hooks, events, err := sessionHooks(hookConfig("", log.server(t).URL), Options{})
	if err != nil {
		t.Fatal(err)
	}
	hooks.OnEnd(session.Info{ID: "s1"}, session.Stats{Reason: EndIdle})
	events.drain(5 * time.Second)

	if got := log.all(); len(got) != 1 || got[0]["reason"] != "idle" {
		t.Fatalf("after two failures the event was not delivered: %v", got)
	}
}

func TestEventsAfterShutdownAreDroppedNotFatal(t *testing.T) {
	log := &eventLog{}
	hooks, events, err := sessionHooks(hookConfig("", log.server(t).URL), Options{})
	if err != nil {
		t.Fatal(err)
	}
	events.drain(time.Second)
	events.drain(time.Second)
	hooks.OnEnd(session.Info{ID: "late"}, session.Stats{Reason: EndShutdown})
	if got := log.all(); len(got) != 0 {
		t.Fatalf("an event was sent after the sender closed: %v", got)
	}
}

func TestNoHooksConfiguredCostsNothing(t *testing.T) {
	hooks, events, err := sessionHooks(&config.Config{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if hooks.Resolve != nil || events != nil {
		t.Fatal("a stock server should have no resolver and no event sender")
	}
	hooks.OnStart(session.Info{ID: "s1"})
	hooks.OnEnd(session.Info{ID: "s1"}, session.Stats{})
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

func TestServerRunsStopsAndServesExtraRoutes(t *testing.T) {
	cfg, err := LoadConfig("no-such-file.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Port = freePort(t)
	cfg.Plugins.Directory = t.TempDir()

	srv, err := New(cfg, Options{
		Build: Build{Version: "v9.9.9"},
		Routes: func(mux *http.ServeMux) {
			mux.HandleFunc("/cloud/ping", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "pong") })
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Config() != cfg || srv.Sessions() != 0 {
		t.Fatal("Config or Sessions does not reflect the server")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	base := "http://127.0.0.1:" + cfg.Server.Port
	get := func(path string) (int, string, http.Header) {
		t.Helper()
		var lastErr error
		for range 100 {
			resp, err := http.Get(base + path)
			if err != nil {
				lastErr = err
				time.Sleep(20 * time.Millisecond)
				continue
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(body), resp.Header
		}
		t.Fatalf("GET %s: %v", path, lastErr)
		return 0, "", nil
	}

	if status, body, header := get("/cloud/ping"); status != 200 || body != "pong" || header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("extra route: %d %q, CORS %q", status, body, header.Get("Access-Control-Allow-Origin"))
	}
	if status, body, _ := get("/version"); status != 200 || !strings.Contains(body, "v9.9.9") {
		t.Fatalf("/version: %d %q", status, body)
	}
	if status, _, _ := get("/health"); status != 200 {
		t.Fatalf("/health: %d", status)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v after a clean stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}

func TestRunReportsAPortItCannotServe(t *testing.T) {
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	_, port, _ := net.SplitHostPort(taken.Addr().String())

	cfg, _ := LoadConfig("no-such-file.toml")
	cfg.Server.Port = port
	cfg.Plugins.Directory = t.TempDir()
	srv, err := New(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- srv.Run(context.Background()) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run returned nil although the port was taken")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run kept going with no listener")
	}
}

func TestNewRejectsABadHookURL(t *testing.T) {
	cfg, _ := LoadConfig("no-such-file.toml")
	cfg.Hooks.SessionURL = "not a url"
	if srv, err := New(cfg, Options{}); err == nil {
		srv.Close()
		t.Fatal("New accepted a session_url that is not a URL")
	}
}
