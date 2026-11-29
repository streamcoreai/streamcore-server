package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/streamcoreai/streamcore-server/internal/config"
)

func TestPipelineLogLineCarriesSessionID(t *testing.T) {
	var out bytes.Buffer
	base := slog.New(slog.NewJSONHandler(&out, nil))
	cfg := &config.Config{Realtime: config.RealtimeConfig{Provider: "grok"}}
	conv, err := NewConversationState(cfg, "session-123", "")
	if err != nil {
		t.Fatalf("conversation state: %v", err)
	}

	p, err := New(
		context.Background(),
		cfg,
		base.With("session_id", conv.SessionID),
		nil,
		nil,
		func(interface{}) error { return nil },
		nil,
		nil,
		PeerOptions{},
		conv,
		false,
	)
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}

	func() {
		defer p.recoverKeepAlive("testPanic")
		panic("boom")
	}()

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &entry); err != nil {
		t.Fatalf("pipeline log is not JSON: %q: %v", out.String(), err)
	}
	if entry["session_id"] != "session-123" {
		t.Errorf("session_id = %v, want session-123", entry["session_id"])
	}
	if entry["component"] != "pipeline" {
		t.Errorf("component = %v, want pipeline", entry["component"])
	}
	if entry["goroutine"] != "testPanic" {
		t.Errorf("goroutine = %v, want testPanic", entry["goroutine"])
	}
}
