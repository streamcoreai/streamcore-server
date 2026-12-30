package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"runtime/debug"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/rag"
)

// Hooks let whatever embeds the server decide how each session runs and hear
// when it starts and ends. All are optional.
type Hooks struct {
	// Resolve is asked once, when a session is about to be created. It is not
	// asked again on a resume or an ICE restart. A nil Setup runs the session
	// on the server's own configuration. A *Refusal is passed on to the
	// client; any other error is logged and answered with 502.
	Resolve func(ctx context.Context, req Request) (*Setup, error)

	// OnStart fires once the caller has been answered. OnEnd fires once for
	// every session OnStart fired for. Both run on the goroutine that noticed,
	// so they should hand off anything slow.
	OnStart func(Info)
	OnEnd   func(Info, Stats)
}

// Request is what is known about a caller before their session exists.
type Request struct {
	// ResourceID is the token's verified "sub" claim, or the trusted
	// X-StreamCore-Resource-Id header when there is no token.
	ResourceID string
	// Claims are the token's verified claims. Nil without JWT auth.
	Claims map[string]any
	// Query is the query string of the POST /whip.
	Query url.Values
	// ClientIP is the caller's address, honouring X-Forwarded-For.
	ClientIP string
}

// Setup is how one session should run.
type Setup struct {
	// Config replaces the server's configuration for this session: prompt,
	// providers, voice, pipeline tuning. Nil keeps the server's. Its [server]
	// section is ignored. The address, ports and secrets are the process's.
	Config *config.Config

	// MaxSession caps the session's length. The shortest of this, the token's
	// limit and server.max_session_ms applies.
	MaxSession time.Duration

	// Plugins and Skills name what this session may use. Nil means everything
	// that loaded; an empty Plugins list means no tools at all.
	Plugins []string
	Skills  []string

	// PluginContext is sent to a plugin with each request it gets for this
	// session, keyed by plugin name.
	PluginContext map[string]json.RawMessage

	// Knowledge replaces the server's RAG client for this session.
	Knowledge rag.Client

	// Metadata is handed back unchanged in Info, so the code that receives the
	// events can tell whose session it was without a lookup.
	Metadata map[string]string
}

// Refusal turns a caller away with a status and a message they can be shown.
type Refusal struct {
	Status  int
	Message string
}

func (r *Refusal) Error() string { return fmt.Sprintf("refused (%d): %s", r.Status, r.Message) }

// Info identifies a session in the start and end events.
type Info struct {
	ID         string
	ResourceID string
	ClientIP   string
	Query      url.Values
	Started    time.Time
	Metadata   map[string]string
}

// End reasons reported in Stats.
const (
	EndHangup    = "hangup"     // the client sent DELETE
	EndIdle      = "idle"       // the client vanished and the grace period ran out
	EndTimeLimit = "time_limit" // the session reached its time limit
	EndShutdown  = "shutdown"   // the server is stopping
)

// Stats describe a finished session.
type Stats struct {
	// Ended is when the caller was last connected. For an idle session that is
	// when its last peer left, not when the reaper got to it, so nobody is
	// charged for the grace period.
	Ended    time.Time
	Duration time.Duration
	Reason   string
}

// SetHooks installs the hooks. Call it before the server takes traffic.
func (m *Manager) SetHooks(h Hooks) { m.hooks = h }

// Resolve asks the embedding code how a new session should run. It returns
// nil, nil when nobody is listening.
func (m *Manager) Resolve(ctx context.Context, req Request) (*Setup, error) {
	if m.hooks.Resolve == nil {
		return nil, nil
	}
	return m.hooks.Resolve(ctx, req)
}

// Started reports that a session's caller has been answered. Only the first
// call for a session does anything, so a resume does not start it twice.
func (m *Manager) Started(s *Session, req Request) {
	info, first := s.markStarted(req)
	if !first || m.hooks.OnStart == nil {
		return
	}
	defer recoverHook("OnStart", s.ID)
	m.hooks.OnStart(info)
}

// ended reports a session that has been closed. Call it without m.mu held.
func (m *Manager) ended(s *Session, reason string, at time.Time) {
	info, ok := s.markEnded()
	if !ok {
		return
	}
	if at.Before(info.Started) {
		at = info.Started
	}
	outcome := "ended"
	if s.panicked.Load() {
		outcome = "panicked"
	} else if reason == EndIdle {
		outcome = "reaped"
	}
	m.Metrics.Session(outcome, at.Sub(info.Started))
	if m.hooks.OnEnd == nil {
		return
	}
	defer recoverHook("OnEnd", s.ID)
	m.hooks.OnEnd(info, Stats{Ended: at, Duration: at.Sub(info.Started), Reason: reason})
}

// A hook that panics must not take the signalling path, or the reaper, with it.
func recoverHook(name, sessionID string) {
	if r := recover(); r != nil {
		log.Printf("[manager] %s hook panicked for session %s: %v\n%s", name, sessionID, r, debug.Stack())
	}
}
