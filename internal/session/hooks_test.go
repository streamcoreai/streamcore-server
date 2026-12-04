package session

import (
	"sync"
	"testing"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/plugin"
)

// recorder collects the events a manager reports.
type recorder struct {
	mu     sync.Mutex
	starts []Info
	ends   []Stats
}

func (r *recorder) hooks() Hooks {
	return Hooks{
		OnStart: func(info Info) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.starts = append(r.starts, info)
		},
		OnEnd: func(_ Info, stats Stats) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.ends = append(r.ends, stats)
		},
	}
}

func (r *recorder) counts() (starts, ends int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.starts), len(r.ends)
}

func (r *recorder) lastEnd(t *testing.T) Stats {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ends) == 0 {
		t.Fatal("no end event was reported")
	}
	return r.ends[len(r.ends)-1]
}

func recordedManager(graceMs int) (*Manager, *recorder) {
	m := testManager(graceMs)
	rec := &recorder{}
	m.SetHooks(rec.hooks())
	return m, rec
}

func TestSetupConfigReplacesEverythingButTheServerSection(t *testing.T) {
	base := &config.Config{}
	base.Server.PublicIP = "203.0.113.7"
	base.Server.TurnSecret = "the-servers-own"
	base.OpenAI.SystemPrompt = "base prompt"
	m := NewManager(base, nil, nil)

	theirs := &config.Config{}
	theirs.Server.PublicIP = "6.6.6.6"
	theirs.OpenAI.SystemPrompt = "front desk prompt"

	s := m.GetOrCreateWith("a", &Setup{Config: theirs})
	if s.cfg.OpenAI.SystemPrompt != "front desk prompt" {
		t.Fatalf("prompt = %q, want the setup's", s.cfg.OpenAI.SystemPrompt)
	}
	if s.cfg.Server.PublicIP != "203.0.113.7" || s.cfg.Server.TurnSecret != "the-servers-own" {
		t.Fatalf("server section came from the setup: %+v", s.cfg.Server)
	}
	if base.OpenAI.SystemPrompt != "base prompt" || theirs.Server.PublicIP != "6.6.6.6" {
		t.Fatal("applying a setup changed a config it did not own")
	}

	other := m.GetOrCreate("b")
	if other.cfg != base {
		t.Fatal("a session with no setup should run on the server's config")
	}
}

func TestSetupDoesNotReshapeAnExistingSession(t *testing.T) {
	m := testManager(30000)
	first := m.GetOrCreate("a")
	theirs := &config.Config{}
	theirs.OpenAI.SystemPrompt = "late"

	again := m.GetOrCreateWith("a", &Setup{Config: theirs})
	if again != first || again.cfg.OpenAI.SystemPrompt == "late" {
		t.Fatal("a setup was applied to a session that already existed")
	}
}

func TestSetupScopesThePlugins(t *testing.T) {
	plugins := plugin.NewManager("")
	m := NewManager(&config.Config{}, plugins, nil)

	open := m.GetOrCreate("open")
	if open.plugins != plugin.Host(plugins) {
		t.Fatal("a session with no setup should see every plugin")
	}
	scoped := m.GetOrCreateWith("scoped", &Setup{Plugins: []string{"calendar"}})
	if scoped.plugins == plugin.Host(plugins) {
		t.Fatal("a plugin list did not narrow the session's view")
	}
}

func TestSessionWithoutAPluginManagerHasNoHost(t *testing.T) {
	m := testManager(30000)
	// A typed nil in the interface would make the pipeline think it had one.
	if s := m.GetOrCreateWith("a", &Setup{Plugins: []string{"calendar"}}); s.plugins != nil {
		t.Fatal("plugins should be a nil interface when the server has no manager")
	}
}

func TestStartIsReportedOnce(t *testing.T) {
	m, rec := recordedManager(30000)
	s := m.GetOrCreateWith("a", &Setup{Metadata: map[string]string{"workspace": "acme"}})
	s.SetResourceID("user-1")

	m.Started(s, Request{ClientIP: "198.51.100.4"})
	m.Started(s, Request{ClientIP: "198.51.100.9"}) // a resume

	if starts, _ := rec.counts(); starts != 1 {
		t.Fatalf("start events = %d, want 1", starts)
	}
	info := rec.starts[0]
	if info.ID != "a" || info.ResourceID != "user-1" || info.ClientIP != "198.51.100.4" || info.Metadata["workspace"] != "acme" {
		t.Fatalf("start event = %+v", info)
	}
}

func TestHangupIsReportedOnceWithItsDuration(t *testing.T) {
	m, rec := recordedManager(30000)
	s := m.GetOrCreate("a")
	m.Started(s, Request{})
	time.Sleep(20 * time.Millisecond)

	m.Remove("a")
	m.Remove("a")

	if _, ends := rec.counts(); ends != 1 {
		t.Fatalf("end events = %d, want 1", ends)
	}
	end := rec.lastEnd(t)
	if end.Reason != EndHangup || end.Duration < 20*time.Millisecond {
		t.Fatalf("end = %+v, want a hangup of at least 20ms", end)
	}
}

func TestSessionThatNeverStartedIsNotReported(t *testing.T) {
	m, rec := recordedManager(30000)
	m.GetOrCreate("a")
	m.Remove("a")
	if starts, ends := rec.counts(); starts != 0 || ends != 0 {
		t.Fatalf("got %d starts and %d ends for a session nobody was answered on", starts, ends)
	}
}

func TestIdleSessionEndsWhenTheCallerLeftNotWhenItWasReaped(t *testing.T) {
	m, rec := recordedManager(1000)
	s := m.GetOrCreate("a")
	m.Started(s, Request{})

	started := rec.starts[0].Started
	left := started.Add(40 * time.Second)
	s.mu.Lock()
	s.idleSince = left
	s.mu.Unlock()

	// Reaped well after the caller went: the grace period is not theirs to pay.
	m.reap(left.Add(30 * time.Second))

	end := rec.lastEnd(t)
	if end.Reason != EndIdle || !end.Ended.Equal(left) || end.Duration != 40*time.Second {
		t.Fatalf("end = %+v, want idle at %s after 40s", end, left)
	}
}

func TestTimeLimitIsReported(t *testing.T) {
	m, rec := recordedManager(30000)
	s := m.GetOrCreate("a")
	m.Started(s, Request{})

	m.LimitSession(s, 10*time.Millisecond)
	waitGone(t, m, "a")

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ends := rec.counts(); ends == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the time limit closed the session without reporting it")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if end := rec.lastEnd(t); end.Reason != EndTimeLimit {
		t.Fatalf("reason = %q, want %q", end.Reason, EndTimeLimit)
	}
}

func TestShutdownReportsEveryLiveSession(t *testing.T) {
	m, rec := recordedManager(30000)
	for _, id := range []string{"a", "b", "c"} {
		m.Started(m.GetOrCreate(id), Request{})
	}
	m.GetOrCreate("never-answered")

	m.CloseAll()

	if _, ends := rec.counts(); ends != 3 {
		t.Fatalf("end events = %d, want 3", ends)
	}
	if end := rec.lastEnd(t); end.Reason != EndShutdown {
		t.Fatalf("reason = %q, want %q", end.Reason, EndShutdown)
	}
}

func TestAPanickingHookDoesNotTakeTheManagerDown(t *testing.T) {
	m := testManager(30000)
	m.SetHooks(Hooks{
		OnStart: func(Info) { panic("start") },
		OnEnd:   func(Info, Stats) { panic("end") },
	})
	s := m.GetOrCreate("a")
	m.Started(s, Request{})
	m.Remove("a")
	if m.Count() != 0 {
		t.Fatal("the session was not removed")
	}
}
