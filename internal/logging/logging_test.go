package logging

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/streamcoreai/streamcore-server/internal/config"
)

func TestSetupJSONWritesOneObjectPerLine(t *testing.T) {
	var out bytes.Buffer
	Setup(config.LoggingConfig{Level: "info", Format: "json"}, &out)

	slog.Info("hello", "session_id", "session-1")

	line := strings.TrimSpace(out.String())
	var entry map[string]any
	if err := json.Unmarshal([]byte(line), &entry); err != nil {
		t.Fatalf("output is not one JSON object per line: %q: %v", line, err)
	}
	if entry["msg"] != "hello" || entry["session_id"] != "session-1" {
		t.Errorf("unexpected entry: %#v", entry)
	}
}

func TestSetupRoutesStandardLogThroughHandler(t *testing.T) {
	var out bytes.Buffer
	Setup(config.LoggingConfig{Level: "info", Format: "json"}, &out)

	log.Print("unmigrated package")

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &entry); err != nil {
		t.Fatalf("standard log output is not structured: %q: %v", out.String(), err)
	}
	if entry["msg"] != "unmigrated package" {
		t.Errorf("msg = %v, want unmigrated package", entry["msg"])
	}
}

func TestSetupFiltersDebugAtInfoLevel(t *testing.T) {
	var out bytes.Buffer
	Setup(config.LoggingConfig{Level: "info", Format: "text"}, &out)

	slog.Debug("hidden")
	slog.Info("shown")

	if strings.Contains(out.String(), "hidden") {
		t.Fatalf("debug line emitted at info level: %q", out.String())
	}
	if !strings.Contains(out.String(), "shown") {
		t.Fatalf("info line missing: %q", out.String())
	}
}

func TestSetupTextFormat(t *testing.T) {
	var out bytes.Buffer
	Setup(config.LoggingConfig{Level: "debug", Format: "text"}, &out)

	slog.Info("hello", "session_id", "session-1")

	if !strings.Contains(out.String(), "msg=hello") || !strings.Contains(out.String(), "session_id=session-1") {
		t.Fatalf("text output missing message or attributes: %q", out.String())
	}
}
