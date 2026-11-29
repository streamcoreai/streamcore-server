package plugin

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildStdioHelper(t *testing.T) string {
	t.Helper()
	name := "stdiohelper"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", binary, "./testdata/stdiohelper")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build stdio helper: %v\n%s", err, output)
	}
	return binary
}

func startStdioFixture(t *testing.T, binary, scenario string, timeoutMs int) *ExternalPlugin {
	t.Helper()
	manifest := Manifest{
		Name:      "fake",
		Exec:      []string{binary, scenario},
		TimeoutMs: timeoutMs,
		Tools:     []ToolSpec{{Name: "fake.echo", Description: "Echo fixture"}},
	}
	host := NewExternalPlugin(manifest, t.TempDir(), "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(host.Stop)
	return host
}

func TestStdioProtocolWithFakeSubprocesses(t *testing.T) {
	binary := buildStdioHelper(t)

	tests := []struct {
		name       string
		scenario   string
		timeoutMs  int
		params     string
		wantResult string
		wantErr    string
	}{
		{
			name:       "request response round trip",
			scenario:   "roundtrip",
			timeoutMs:  1000,
			params:     `{"text":"hello"}`,
			wantResult: `echo:{"text":"hello"}`,
		},
		{
			name:       "garbage output is ignored",
			scenario:   "garbage",
			timeoutMs:  1000,
			params:     `{}`,
			wantResult: "survived garbage",
		},
		{
			name:      "process exits mid call",
			scenario:  "exit-mid-call",
			timeoutMs: 5000,
			params:    `{}`,
			wantErr:   "plugin",
		},
		{
			name:      "unanswered call times out",
			scenario:  "silent",
			timeoutMs: 100,
			params:    `{}`,
			wantErr:   "timed out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host := startStdioFixture(t, binary, tt.scenario, tt.timeoutMs)

			started := time.Now()
			got, err := host.Execute(context.Background(), "fake.echo", "session-1", json.RawMessage(tt.params))
			elapsed := time.Since(started)

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if got != tt.wantResult {
					t.Fatalf("result = %q, want %q", got, tt.wantResult)
				}
				return
			}

			if err == nil {
				t.Fatalf("Execute succeeded with %q, want an error containing %q", got, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
			if elapsed > 2*time.Second {
				t.Errorf("call took %s; failures must stay bounded", elapsed)
			}
		})
	}
}

func TestStdioProcessExitingDuringInitializeFailsStart(t *testing.T) {
	binary := buildStdioHelper(t)
	manifest := Manifest{
		Name:  "fake",
		Exec:  []string{binary, "exit-immediately"},
		Tools: []ToolSpec{{Name: "fake.echo", Description: "Echo fixture"}},
	}
	host := NewExternalPlugin(manifest, t.TempDir(), "")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Start(ctx); err == nil {
		host.Stop()
		t.Fatal("a process that exits during initialize started successfully")
	}
}
