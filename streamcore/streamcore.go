// Package streamcore is the StreamCore voice agent server as a library.
//
// The streamcore-server binary is a few lines around it:
//
//	cfg, err := streamcore.LoadConfig("")
//	srv, err := streamcore.New(cfg, streamcore.Options{})
//	err = srv.Run(ctx)
//
// A program that needs more than config.toml offers, such as per-caller
// prompts, usage metering or routes of its own, builds the same server with
// Options set. It keeps tracking upstream by bumping one module version, with
// no fork to maintain.
package streamcore

import (
	"context"
	"net/http"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/rag"
	"github.com/streamcoreai/streamcore-server/internal/session"
)

// Config is the server configuration, the same structure config.toml fills.
type Config = config.Config

// LoadConfig reads a config.toml, applies environment overrides and defaults,
// and validates it. An empty path means ./config.toml; a missing file is not
// an error and yields the defaults.
func LoadConfig(path string) (*Config, error) { return config.Load(path) }

type (
	// SessionRequest is what is known about a caller before their session
	// exists.
	SessionRequest = session.Request
	// SessionSetup is how one session should run.
	SessionSetup = session.Setup
	// SessionInfo identifies a session in the start and end events.
	SessionInfo = session.Info
	// SessionStats describe a finished session.
	SessionStats = session.Stats
	// Refusal is the error a Resolve hook returns to turn a caller away.
	Refusal = session.Refusal
	// Knowledge is a source of reference text for one session's answers.
	Knowledge = rag.Client
)

// Reasons a session ended, as reported in SessionStats.Reason.
const (
	EndHangup    = session.EndHangup
	EndIdle      = session.EndIdle
	EndTimeLimit = session.EndTimeLimit
	EndShutdown  = session.EndShutdown
)

// Refuse returns the error that turns a caller away from a Resolve hook. The
// message is sent to the client as the response body.
func Refuse(status int, message string) error {
	return &Refusal{Status: status, Message: message}
}

// Build is what the embedding program was stamped with at link time. Empty
// fields fall back to what the Go toolchain recorded in the binary.
type Build struct {
	Version string
	Commit  string
	Date    string
}

// Options are the ways a program embedding the server changes it. The zero
// value gives the stock server.
type Options struct {
	// Resolve decides how each new session runs: its configuration, time
	// limit, plugins and knowledge. It is asked once per session, never on a
	// resume. Returning nil runs the session on the server's configuration.
	// Return Refuse(...) to turn the caller away; any other error is logged
	// and answered with 502.
	//
	// When nil, hooks.session_url from the configuration is used if set.
	Resolve func(ctx context.Context, req SessionRequest) (*SessionSetup, error)

	// OnSessionStart and OnSessionEnd fire once each per session. The end
	// event carries how long the caller was connected and why it ended. They
	// run on the server's own goroutines and should not block.
	//
	// hooks.events_url, if set, receives the same events as well.
	OnSessionStart func(SessionInfo)
	OnSessionEnd   func(SessionInfo, SessionStats)

	// Routes adds handlers to the public listener, next to /whip, /token,
	// /health and /version. They get the server's CORS headers.
	Routes func(mux *http.ServeMux)

	// Build is reported at /version and in the startup log.
	Build Build
}
