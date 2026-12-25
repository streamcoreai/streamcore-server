package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/streamcoreai/streamcore-server/streamcore"
)

// Build metadata, stamped at link time:
//
//	go build -ldflags "-X main.version=v0.1.0 -X main.commit=$(git rev-parse HEAD) -X main.date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
//
// The names are goreleaser's defaults, so a release workflow needs no ldflags
// of its own. Anything left empty falls back to what the Go toolchain recorded
// in the binary.
var (
	version string
	commit  string
	date    string
)

func main() {
	if versionRequested(os.Args[1:]) {
		if err := printVersion(os.Stdout); err != nil {
			log.Fatalf("version: %v", err)
		}
		return
	}

	cfg, err := streamcore.LoadConfig("")
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	srv, err := streamcore.New(cfg, streamcore.Options{
		Build: streamcore.Build{Version: version, Commit: commit, Date: date},
	})
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		// Restore default signal behavior so a second Ctrl+C force-kills.
		stop()
		// Safety net: force exit after timeout if graceful shutdown stalls.
		time.Sleep(5 * time.Second)
		log.Println("Shutdown timed out, forcing exit")
		os.Exit(1)
	}()

	if err := srv.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
