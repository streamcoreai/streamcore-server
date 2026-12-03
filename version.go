package main

import (
	"fmt"
	"io"
	"runtime/debug"
)

// version, commit, and date are stamped at release time with:
// go build -ldflags "-X main.version=... -X main.commit=... -X main.date=..."
var (
	version string
	commit  string
	date    string
)

type buildMetadata struct {
	Version string
	Commit  string
	Date    string
}

func (m buildMetadata) String() string {
	return fmt.Sprintf("streamcore-server %s (commit %s, built %s)", m.Version, m.Commit, m.Date)
}

func versionRequested(args []string) bool {
	for _, arg := range args {
		if arg == "-version" || arg == "--version" {
			return true
		}
	}
	return false
}

func currentBuildMetadata() buildMetadata {
	stamped := buildMetadata{Version: version, Commit: commit, Date: date}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return resolveBuildMetadata(stamped, nil)
	}
	return resolveBuildMetadata(stamped, info)
}

func resolveBuildMetadata(stamped buildMetadata, info *debug.BuildInfo) buildMetadata {
	if info != nil {
		if stamped.Version == "" && info.Main.Version != "" && info.Main.Version != "(devel)" {
			stamped.Version = info.Main.Version
		}

		var revision, revisionTime, modified string
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.time":
				revisionTime = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
		if stamped.Commit == "" && revision != "" {
			stamped.Commit = revision
			if modified == "true" {
				stamped.Commit += "-dirty"
			}
		}
		if stamped.Date == "" {
			stamped.Date = revisionTime
		}
	}

	if stamped.Version == "" {
		stamped.Version = "dev"
	}
	if stamped.Commit == "" {
		stamped.Commit = "unknown"
	}
	if stamped.Date == "" {
		stamped.Date = "unknown"
	}
	return stamped
}

func printVersion(w io.Writer) error {
	_, err := fmt.Fprintln(w, currentBuildMetadata())
	return err
}
