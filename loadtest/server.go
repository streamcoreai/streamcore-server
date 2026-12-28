package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// server is a StreamCore server running as its own process, so its CPU and
// memory can be told apart from the callers'.
type server struct {
	cmd      *exec.Cmd
	exited   chan struct{}
	endpoint string
	debug    string
}

const serverConfig = `
[server]
port = "%s"

[debug]
bind = "%s"

[plugins]
directory = "%s"

[stt]
provider = "moonshine"

[llm]
provider = "agent"

[tts]
provider = "moonshine"

[moonshine]
stt_url = "ws://%[4]s/stt"
tts_url = "http://%[4]s"

[agent]
url = "http://%[4]s/agent"
`

// startServer runs binary in dir against the mock providers and waits until it
// answers. Its log goes to dir/server.log.
func startServer(ctx context.Context, binary, dir, mocks string) (*server, error) {
	public, err := freePort(ctx)
	if err != nil {
		return nil, err
	}
	debug, err := freePort(ctx)
	if err != nil {
		return nil, err
	}
	s := &server{
		exited:   make(chan struct{}),
		endpoint: "http://127.0.0.1:" + public,
		debug:    "127.0.0.1:" + debug,
	}
	plugins := filepath.Join(dir, "no-plugins")
	if err := os.MkdirAll(plugins, 0o755); err != nil {
		return nil, err
	}
	config := fmt.Sprintf(serverConfig, public, s.debug, plugins, mocks)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o600); err != nil {
		return nil, err
	}
	logFile, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = logFile.Close() }() // the server keeps its own handle

	s.cmd = exec.CommandContext(ctx, binary)
	s.cmd.Dir = dir
	s.cmd.Stdout, s.cmd.Stderr = logFile, logFile
	if err := s.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		_ = s.cmd.Wait()
		close(s.exited)
	}()

	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		if _, err := get(ctx, s.endpoint+"/health"); err == nil {
			return s, nil
		}
		select {
		case <-s.exited:
			return nil, errors.New("the server exited at startup")
		case <-time.After(50 * time.Millisecond):
		}
	}
	s.stop()
	return nil, errors.New("the server did not become healthy")
}

func (s *server) stop() {
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.exited
	}
}

func (s *server) goroutines(ctx context.Context) (int, error) {
	body, err := get(ctx, "http://"+s.debug+"/debug/pprof/goroutine?debug=1")
	if err != nil {
		return 0, err
	}
	var n int
	_, err = fmt.Sscanf(string(body), "goroutine profile: total %d", &n)
	return n, err
}

func get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func freePort(ctx context.Context) (string, error) {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

// cpuTime is the CPU time a process has used, read from /proc.
func cpuTime(pid int) (time.Duration, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// The process name is in brackets and may hold anything, so count the
	// fields after it: user and system time are the 12th and 13th.
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(fields) < 13 {
		return 0, errors.New("unexpected /proc stat format")
	}
	user, err1 := strconv.ParseInt(fields[11], 10, 64)
	system, err2 := strconv.ParseInt(fields[12], 10, 64)
	const tick = time.Second / 100 // USER_HZ, the same on every Linux platform Go supports
	return time.Duration(user+system) * tick, errors.Join(err1, err2)
}

// memory is a process's resident set in bytes, read from /proc.
func memory(pid int) (int64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, errors.New("unexpected /proc statm format")
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	return pages * int64(os.Getpagesize()), err
}
