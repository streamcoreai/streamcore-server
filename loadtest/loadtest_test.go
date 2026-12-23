package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ms = time.Millisecond

func TestSpeechFixture(t *testing.T) {
	s, err := loadSpeech()
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Duration(len(s.packets)) * frameTime; got != 5100*ms {
		t.Errorf("speech is %v long, want 5.1s", got)
	}
	if got := s.longestPause(); got >= 300*ms {
		t.Errorf("a pause of %v would split the turn at the default -stt-delay", got)
	}
	if got := len(s.reply(5 * time.Second)); got != 5*16000*2 {
		t.Errorf("reply has %d bytes", got)
	}
}

func TestReadWAVRejects(t *testing.T) {
	stereo := append([]byte(nil), speechWAV...)
	stereo[22] = 2
	for name, data := range map[string][]byte{
		"empty": nil, "text": []byte("this is not audio"), "truncated": speechWAV[:1000], "stereo": stereo,
	} {
		if _, err := readWAV(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCountGaps(t *testing.T) {
	// Each value is a packet's delay against a steady 20 ms stream.
	for _, tt := range []struct {
		name   string
		delays []time.Duration
		want   int
	}{
		{"steady", []time.Duration{0, 0, 0, 0}, 0},
		{"jitter the buffer hides", []time.Duration{0, 50 * ms, 10 * ms, 60 * ms}, 0},
		{"one stall delays the rest", []time.Duration{0, 100 * ms, 100 * ms, 100 * ms}, 1},
		{"two stalls", []time.Duration{0, 100 * ms, 100 * ms, 200 * ms}, 2},
	} {
		start := time.Now()
		var arrivals []time.Time
		for i, d := range tt.delays {
			arrivals = append(arrivals, start.Add(time.Duration(i)*frameTime+d))
		}
		if got := countGaps(arrivals); got != tt.want {
			t.Errorf("%s: %d gaps, want %d", tt.name, got, tt.want)
		}
	}
}

func TestPercentile(t *testing.T) {
	values := []time.Duration{40, 10, 30, 20}
	for p, want := range map[float64]time.Duration{0: 10, 50: 20, 75: 30, 95: 40, 100: 40} {
		if got := percentile(values, p); got != want {
			t.Errorf("p%v = %d, want %d", p, got, want)
		}
	}
	if percentile(nil, 95) != 0 {
		t.Error("no values should give 0")
	}
}

func TestCapacity(t *testing.T) {
	step := func(calls, established int, latency time.Duration, err error) stepResult {
		return stepResult{calls: calls, established: established, turns: []turnResult{{firstAudio: latency}, {firstAudio: latency, err: err}}}
	}
	good := step(5, 5, 1000*ms, nil)
	for _, tt := range []struct {
		name string
		next stepResult
		want int
	}{
		{"keeps up", step(10, 10, 1200*ms, nil), 10},
		{"slower", step(10, 10, 1201*ms, nil), 5},
		{"refused calls", step(10, 9, 1000*ms, nil), 5},
		{"failed turn", step(10, 10, 1000*ms, errors.New("no reply")), 5},
		{"no turns", stepResult{calls: 10, established: 10}, 5},
	} {
		// A later step that looks fine does not make up for one that failed.
		later := step(20, 20, 1000*ms, nil)
		want := tt.want
		if want == 10 {
			want = 20
		}
		if got := capacity([]stepResult{good, tt.next, later}); got != want {
			t.Errorf("%s: capacity %d, want %d", tt.name, got, want)
		}
	}
	if got := capacity([]stepResult{step(5, 4, 1000*ms, nil)}); got != 0 {
		t.Errorf("failed first step: capacity %d, want 0", got)
	}
}

func TestParseSteps(t *testing.T) {
	if got, err := parseSteps("1, 5,20"); err != nil || len(got) != 3 || got[2] != 20 {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", "0", "-1", "5,5", "10,5", "a"} {
		if _, err := parseSteps(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestSeparateIPs(t *testing.T) {
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen[r.Header.Get("X-Forwarded-For")]++
	}))
	defer srv.Close()
	client := &http.Client{Transport: &separateIPs{next: srv.Client().Transport}}
	for range 300 {
		resp, err := client.Post(srv.URL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(seen) != 300 {
		t.Errorf("%d addresses for 300 sessions", len(seen))
	}
}

// TestRealCalls runs a small step against the real server. It opens more
// sessions than the server allows one address in a minute.
func TestRealCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and calls a server")
	}
	if raceDetector {
		t.Skip("go-sdk has a data race in Disconnect")
	}
	binary := filepath.Join(t.TempDir(), "server")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s, err := loadSpeech()
	if err != nil {
		t.Fatal(err)
	}
	o := options{
		ramp: time.Second, duration: 9 * time.Second, reply: time.Second, server: binary,
		delays: delays{stt: 300 * ms, llm: 200 * ms, tts: 100 * ms},
	}
	mocks, stop, err := startMocks(o.delays, s.reply(o.reply))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	original := http.DefaultTransport
	http.DefaultTransport = &separateIPs{next: original}
	defer func() { http.DefaultTransport = original }()

	// Long enough for the second turn, the first to begin after the ramp.
	const calls = 35
	result, err := runStep(context.Background(), o, s, t.TempDir(), mocks, calls)
	if err != nil {
		t.Fatal(err)
	}
	if result.established != calls || result.failed() != 0 || len(result.turns) < calls {
		t.Errorf("%d of %d connected, %d turns, %d failed", result.established, calls, len(result.turns), result.failed())
	}
	// The mocks alone take 600 ms, so anything faster was not a real turn.
	if got := result.firstAudio(0); got < 600*ms {
		t.Errorf("first audio after %v", got)
	}
	if result.serverCPU <= 0 || result.memory <= 0 || result.goroutines <= 0 {
		t.Errorf("no resource use recorded: %+v", result)
	}
	var out strings.Builder
	if err := printReport(&out, []stepResult{result}); err != nil || !strings.Contains(out.String(), "|    35 |") {
		t.Errorf("report: %v\n%s", err, out.String())
	}
}
