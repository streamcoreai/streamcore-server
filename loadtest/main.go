// Command loadtest measures how many concurrent calls a StreamCore server
// holds. It starts the server against mock providers, calls it with more and
// more WHIP clients, and prints what each step cost. See docs/load-testing.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type options struct {
	steps    []int
	ramp     time.Duration
	duration time.Duration
	reply    time.Duration
	delays   delays
	server   string
}

func main() {
	log.SetFlags(log.Ltime)
	var o options
	calls := flag.String("calls", "5,25,50,100", "concurrent calls in each step, comma separated")
	flag.DurationVar(&o.ramp, "ramp", 12*time.Second, "time over which a step's calls are started")
	flag.DurationVar(&o.duration, "duration", time.Minute, "time each step is measured for")
	flag.DurationVar(&o.reply, "reply", 5*time.Second, "length of each agent reply")
	flag.DurationVar(&o.delays.stt, "stt-delay", 300*time.Millisecond, "mock STT: end of speech to final transcript")
	flag.DurationVar(&o.delays.llm, "llm-delay", 300*time.Millisecond, "mock LLM: time to first token")
	flag.DurationVar(&o.delays.tts, "tts-delay", 150*time.Millisecond, "mock TTS: time to first audio")
	flag.StringVar(&o.server, "server", "", "server binary to test (default: build the one in the parent directory)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	if o.steps, err = parseSteps(*calls); err == nil {
		err = run(ctx, o)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func parseSteps(list string) ([]int, error) {
	var steps []int
	for field := range strings.SplitSeq(list, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || n < 1 || len(steps) > 0 && n <= steps[len(steps)-1] {
			return nil, fmt.Errorf("-calls %q: want increasing numbers such as 5,25,50", list)
		}
		steps = append(steps, n)
	}
	return steps, nil
}

func run(ctx context.Context, o options) error {
	if _, err := cpuTime(os.Getpid()); err != nil {
		return fmt.Errorf("the load test reads CPU and memory from /proc, so it needs Linux: %w", err)
	}
	s, err := loadSpeech()
	if err != nil {
		return err
	}
	if pause := s.longestPause(); o.delays.stt <= pause {
		return fmt.Errorf("-stt-delay must be above %v, the longest pause in the recording, or one turn becomes two", pause)
	}
	if o.reply < frameTime || o.duration <= 0 || o.ramp < 0 {
		return errors.New("-reply and -duration must be positive, and -ramp not negative")
	}
	o.reply = o.reply.Truncate(frameTime)

	dir, err := os.MkdirTemp("", "streamcore-loadtest-")
	if err != nil {
		return err
	}
	if o.server == "" {
		log.Print("building the server")
		o.server = filepath.Join(dir, "server")
		build := exec.CommandContext(ctx, "go", "build", "-o", o.server, ".")
		build.Dir = ".."
		if out, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("build the server (run this from loadtest/): %w\n%s", err, out)
		}
	} else if o.server, err = filepath.Abs(o.server); err != nil {
		return err
	}
	mocks, stopMocks, err := startMocks(o.delays, s.reply(o.reply))
	if err != nil {
		return err
	}
	defer stopMocks()
	http.DefaultTransport = &separateIPs{next: http.DefaultTransport}

	log.Printf("server log: %s", filepath.Join(dir, "server.log"))
	var results []stepResult
	for _, calls := range o.steps {
		log.Printf("%d calls: starting over %v, then measuring for %v", calls, o.ramp, o.duration)
		result, err := runStep(ctx, o, s, dir, mocks, calls)
		if err != nil {
			if ctx.Err() != nil {
				_ = os.RemoveAll(dir)
			}
			return fmt.Errorf("%d calls: %w", calls, err)
		}
		results = append(results, result)
	}

	fmt.Printf("\n%d CPUs, %s/%s. Mock delays: STT %v, LLM %v, TTS %v.\n\n",
		runtime.NumCPU(), runtime.GOOS, runtime.GOARCH, o.delays.stt, o.delays.llm, o.delays.tts)
	if err := printReport(os.Stdout, results); err != nil {
		return err
	}
	fmt.Printf("\nHighest step the server kept up with: %d calls.\n", capacity(results))
	return os.RemoveAll(dir)
}

// runStep starts a fresh server and holds calls conversations on it. Only the
// turns that begin after the ramp count.
func runStep(ctx context.Context, o options, s *speech, dir, mocks string, calls int) (stepResult, error) {
	result := stepResult{calls: calls}
	srv, err := startServer(ctx, o.server, dir, mocks)
	if err != nil {
		return result, err
	}
	defer srv.stop()

	var (
		mu     sync.Mutex
		turns  []turnResult
		lost   = map[string]int{}
		wg     sync.WaitGroup
		frames = int(o.reply / frameTime)
	)
	callCtx, hangUp := context.WithCancel(ctx)
	defer wg.Wait()
	defer hangUp()
	from := time.Now().Add(o.ramp)
	until := from.Add(o.duration)
	for i := range calls {
		wg.Go(func() {
			// Spread out, so callers do not all speak at once.
			if !wait(callCtx, o.ramp*time.Duration(i)/time.Duration(calls)) {
				return
			}
			c, err := dial(callCtx, srv.endpoint+"/whip", s, frames)
			if err != nil {
				mu.Lock()
				lost[err.Error()]++
				mu.Unlock()
				return
			}
			defer c.client.Disconnect()
			mu.Lock()
			result.established++
			mu.Unlock()
			c.talk(callCtx, until, func(t turnResult) {
				mu.Lock()
				defer mu.Unlock()
				turns = append(turns, t)
			})
		})
	}
	if !wait(ctx, o.ramp) {
		return result, ctx.Err()
	}

	serverStart, err1 := cpuTime(srv.cmd.Process.Pid)
	callerStart, err2 := cpuTime(os.Getpid())
	if err := errors.Join(err1, err2); err != nil {
		return result, err
	}
	for time.Now().Before(until) {
		select {
		case <-srv.exited:
			return result, errors.New("the server exited")
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(min(time.Second, time.Until(until))):
		}
		rss, err1 := memory(srv.cmd.Process.Pid)
		goroutines, err2 := srv.goroutines(ctx)
		if err := errors.Join(err1, err2); err != nil {
			return result, err
		}
		result.memory = max(result.memory, rss)
		result.goroutines = max(result.goroutines, goroutines)
	}
	measured := time.Since(from).Seconds()
	serverEnd, err1 := cpuTime(srv.cmd.Process.Pid)
	callerEnd, err2 := cpuTime(os.Getpid())
	if err := errors.Join(err1, err2); err != nil {
		return result, err
	}
	result.serverCPU = (serverEnd - serverStart).Seconds() / measured
	result.callerCPU = (callerEnd - callerStart).Seconds() / measured

	wg.Wait()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	for _, t := range turns {
		if t.started.Before(from) {
			continue
		}
		result.turns = append(result.turns, t)
		if t.err != nil {
			lost[t.err.Error()]++
		}
	}
	for reason, n := range lost {
		log.Printf("%d calls: %d × %s", calls, n, reason)
	}
	return result, nil
}
