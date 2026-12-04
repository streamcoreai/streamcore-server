package streamcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/session"
)

const defaultHookTimeout = 3 * time.Second

// sessionHooks combines the hooks set in code with the ones named in the
// [hooks] section. Code wins for Resolve, since two answers cannot both
// apply. Events go to both.
func sessionHooks(cfg *Config, opts Options) (session.Hooks, *eventSender, error) {
	for name, raw := range map[string]string{"session_url": cfg.Hooks.SessionURL, "events_url": cfg.Hooks.EventsURL} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return session.Hooks{}, nil, fmt.Errorf("[hooks] %s must be an http or https URL", name)
		}
	}

	timeout := defaultHookTimeout
	if cfg.Hooks.TimeoutMs > 0 {
		timeout = time.Duration(cfg.Hooks.TimeoutMs) * time.Millisecond
	}

	hooks := session.Hooks{Resolve: opts.Resolve}
	if hooks.Resolve == nil && cfg.Hooks.SessionURL != "" {
		hooks.Resolve = webhookResolver(cfg, timeout)
		log.Printf("Session hook: %s", cfg.Hooks.SessionURL)
	}

	var events *eventSender
	if cfg.Hooks.EventsURL != "" {
		events = newEventSender(cfg.Hooks.EventsURL, cfg.Hooks.APIKey, timeout)
		log.Printf("Session events: %s", cfg.Hooks.EventsURL)
	}

	hooks.OnStart = func(info session.Info) {
		if opts.OnSessionStart != nil {
			opts.OnSessionStart(info)
		}
		events.send(startedEvent(info))
	}
	hooks.OnEnd = func(info session.Info, stats session.Stats) {
		if opts.OnSessionEnd != nil {
			opts.OnSessionEnd(info, stats)
		}
		events.send(endedEvent(info, stats))
	}
	return hooks, events, nil
}

// resolveRequest is the body POSTed to hooks.session_url.
type resolveRequest struct {
	ResourceID string         `json:"resource_id,omitempty"`
	Claims     map[string]any `json:"claims,omitempty"`
	Query      url.Values     `json:"query,omitempty"`
	ClientIP   string         `json:"client_ip,omitempty"`
}

// resolveReply is what hooks.session_url answers with. Every field is
// optional; an empty object runs the session on the server's configuration.
type resolveReply struct {
	// Allow is a pointer so that leaving it out means yes.
	Allow   *bool  `json:"allow"`
	Status  int    `json:"status"`
	Message string `json:"message"`

	MaxSessionMs  int64                      `json:"max_session_ms"`
	Plugins       []string                   `json:"plugins"`
	Skills        []string                   `json:"skills"`
	PluginContext map[string]json.RawMessage `json:"plugin_context"`
	Metadata      map[string]string          `json:"metadata"`

	// ConfigTOML is config.toml text laid over the server's configuration
	// for this session only.
	ConfigTOML string `json:"config_toml"`
}

func webhookResolver(cfg *Config, timeout time.Duration) func(context.Context, session.Request) (*session.Setup, error) {
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context, req session.Request) (*session.Setup, error) {
		body, err := json.Marshal(resolveRequest{
			ResourceID: req.ResourceID,
			Claims:     req.Claims,
			Query:      req.Query,
			ClientIP:   req.ClientIP,
		})
		if err != nil {
			return nil, fmt.Errorf("session hook: encode request: %w", err)
		}

		raw, err := postJSON(ctx, client, cfg.Hooks.SessionURL, cfg.Hooks.APIKey, body)
		if err != nil {
			return nil, fmt.Errorf("session hook: %w", err)
		}

		var reply resolveReply
		if err := json.Unmarshal(raw, &reply); err != nil {
			return nil, fmt.Errorf("session hook: reply is not JSON: %w", err)
		}
		return setupFrom(cfg, reply)
	}
}

func setupFrom(cfg *config.Config, reply resolveReply) (*session.Setup, error) {
	if reply.Allow != nil && !*reply.Allow {
		message := reply.Message
		if message == "" {
			message = "session refused"
		}
		return nil, Refuse(reply.Status, message)
	}

	setup := &session.Setup{
		MaxSession:    time.Duration(reply.MaxSessionMs) * time.Millisecond,
		Plugins:       reply.Plugins,
		Skills:        reply.Skills,
		PluginContext: reply.PluginContext,
		Metadata:      reply.Metadata,
	}
	if reply.ConfigTOML != "" {
		overlaid, err := cfg.Overlay(reply.ConfigTOML)
		if err != nil {
			return nil, fmt.Errorf("session hook: %w", err)
		}
		setup.Config = overlaid
	}
	return setup, nil
}

// sessionEvent is the body POSTed to hooks.events_url.
type sessionEvent struct {
	Event      string            `json:"event"`
	SessionID  string            `json:"session_id"`
	ResourceID string            `json:"resource_id,omitempty"`
	ClientIP   string            `json:"client_ip,omitempty"`
	Query      url.Values        `json:"query,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	StartedAt  time.Time         `json:"started_at"`
	EndedAt    *time.Time        `json:"ended_at,omitempty"`
	DurationMs *int64            `json:"duration_ms,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

func startedEvent(info session.Info) sessionEvent {
	return sessionEvent{
		Event:      "session.started",
		SessionID:  info.ID,
		ResourceID: info.ResourceID,
		ClientIP:   info.ClientIP,
		Query:      info.Query,
		Metadata:   info.Metadata,
		StartedAt:  info.Started.UTC(),
	}
}

func endedEvent(info session.Info, stats session.Stats) sessionEvent {
	event := startedEvent(info)
	event.Event = "session.ended"
	ended := stats.Ended.UTC()
	ms := stats.Duration.Milliseconds()
	event.EndedAt, event.DurationMs, event.Reason = &ended, &ms, stats.Reason
	return event
}

// eventSender delivers session events in the background, in order, so a slow
// receiver never holds up a call. A nil sender drops everything.
type eventSender struct {
	url, apiKey string
	client      *http.Client
	queue       chan sessionEvent
	done        chan struct{}
	closing     sync.Once
}

// Roomy enough for a burst of hangups. Past it events are dropped and logged,
// because blocking here would stall the signalling path.
const eventQueueSize = 1024

// An end event is what a bill is built from, so one failed POST is not the
// end of it.
var eventRetryDelays = []time.Duration{0, 500 * time.Millisecond, 2 * time.Second}

func newEventSender(url, apiKey string, timeout time.Duration) *eventSender {
	s := &eventSender{
		url:    url,
		apiKey: apiKey,
		client: &http.Client{Timeout: timeout},
		queue:  make(chan sessionEvent, eventQueueSize),
		done:   make(chan struct{}),
	}
	go s.run()
	return s
}

func (s *eventSender) send(event sessionEvent) {
	if s == nil {
		return
	}
	// drain closes the queue, and a session can still end while it does.
	defer func() {
		if recover() != nil {
			log.Printf("[hooks] dropped %s for session %s: the server is stopping", event.Event, event.SessionID)
		}
	}()
	select {
	case s.queue <- event:
	default:
		log.Printf("[hooks] event queue full, dropped %s for session %s", event.Event, event.SessionID)
	}
}

func (s *eventSender) run() {
	defer close(s.done)
	for event := range s.queue {
		body, err := json.Marshal(event)
		if err != nil {
			log.Printf("[hooks] encode %s: %v", event.Event, err)
			continue
		}
		for attempt, delay := range eventRetryDelays {
			time.Sleep(delay)
			if _, err = postJSON(context.Background(), s.client, s.url, s.apiKey, body); err == nil {
				break
			}
			log.Printf("[hooks] %s for session %s, attempt %d: %v", event.Event, event.SessionID, attempt+1, err)
		}
	}
}

// drain stops taking events and waits up to limit for the queued ones to go.
func (s *eventSender) drain(limit time.Duration) {
	if s == nil {
		return
	}
	s.closing.Do(func() { close(s.queue) })
	select {
	case <-s.done:
	case <-time.After(limit):
		log.Printf("[hooks] gave up delivering session events after %s", limit)
	}
}

func postJSON(ctx context.Context, client *http.Client, target, apiKey string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s answered %d", target, resp.StatusCode)
	}
	return raw, nil
}
