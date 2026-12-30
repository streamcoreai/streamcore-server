package streamcore

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/streamcoreai/streamcore-server/internal/session"
)

func TestMetricsListener(t *testing.T) {
	cfg := &Config{}
	cfg.Metrics.Bind = "127.0.0.1:0"
	s, err := New(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
	scrape := func() string {
		t.Helper()
		resp, err := http.Get("http://" + s.metrics.Addr + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatal(resp.StatusCode)
		}

		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	call := s.sessions.GetOrCreate("private-id")
	s.sessions.Started(call, session.Request{})
	if !strings.Contains(scrape(), "streamcore_sessions_active 1\n") {
		t.Fatal("missing live session")
	}
	s.sessions.Metrics.Turn("tts_first_audio", 250)
	s.sessions.Metrics.Request("llm", "private-id")(nil)
	s.sessions.Remove(call.ID)
	data := scrape()
	for _, sample := range []string{
		"streamcore_sessions_active 0",
		`streamcore_sessions_total{outcome="ended"} 1`,
		"streamcore_session_duration_seconds_count 1",
		`streamcore_turn_latency_seconds_count{stage="tts_first_audio"} 1`,
		`streamcore_turn_latency_seconds_sum{stage="tts_first_audio"} 0.25`,
		`streamcore_provider_requests_total{kind="llm",outcome="ok",provider="unknown"} 1`,
	} {
		if !strings.Contains(data, sample+"\n") {
			t.Errorf("missing %s", sample)
		}
	}
	if strings.Contains(data, "private-id") || strings.Contains(data, "session_id") {
		t.Fatal("unbounded label")
	}
}

func TestMetricsDisabled(t *testing.T) {
	s, err := New(&Config{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.metrics != nil || s.sessions.Metrics.Recorder != nil {
		t.Fatal("metrics enabled without bind")
	}
}
