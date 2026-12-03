package main

import (
	"bytes"
	"runtime/debug"
	"strings"
	"testing"
)

func testBuildInfo(moduleVersion, revision, revisionTime, modified string) *debug.BuildInfo {
	info := &debug.BuildInfo{
		Main: debug.Module{Version: moduleVersion},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: revision},
			{Key: "vcs.time", Value: revisionTime},
			{Key: "vcs.modified", Value: modified},
		},
	}
	return info
}

func TestStampedReleaseMetadataWinsOverBuildInfo(t *testing.T) {
	stamped := buildMetadata{
		Version: "v0.1.0",
		Commit:  "0123456789abcdef",
		Date:    "2026-11-29T00:00:00Z",
	}
	info := testBuildInfo("v9.9.9", "fedcba9876543210", "2020-01-01T00:00:00Z", "false")

	got := resolveBuildMetadata(stamped, info)

	if got != stamped {
		t.Fatalf("metadata = %+v, want stamped %+v", got, stamped)
	}
}

func TestPlainBuildFallsBackToModuleVersionAndVCSStamp(t *testing.T) {
	info := testBuildInfo("v0.1.0", "0123456789abcdef", "2026-11-29T00:00:00Z", "false")

	got := resolveBuildMetadata(buildMetadata{}, info)

	if got.Version != "v0.1.0" {
		t.Errorf("version = %q, want module version", got.Version)
	}
	if got.Commit != "0123456789abcdef" {
		t.Errorf("commit = %q, want VCS revision", got.Commit)
	}
	if got.Date != "2026-11-29T00:00:00Z" {
		t.Errorf("date = %q, want VCS time", got.Date)
	}
}

func TestLocalDevelopmentBuildStillReportsTheVCSStamp(t *testing.T) {
	info := testBuildInfo("(devel)", "0123456789abcdef", "2026-11-29T00:00:00Z", "true")

	got := resolveBuildMetadata(buildMetadata{}, info)

	if got.Version != "dev" {
		t.Errorf("version = %q, want dev", got.Version)
	}
	if got.Commit != "0123456789abcdef-dirty" {
		t.Errorf("commit = %q, want dirty VCS revision", got.Commit)
	}
	if got.Date != "2026-11-29T00:00:00Z" {
		t.Errorf("date = %q, want VCS time", got.Date)
	}
}

func TestMetadataWithoutBuildInfoIsNeverEmpty(t *testing.T) {
	got := resolveBuildMetadata(buildMetadata{}, nil)

	if got.Version == "" || got.Commit == "" || got.Date == "" {
		t.Fatalf("metadata has an empty field: %+v", got)
	}
}

func TestVersionOutputNamesVersionCommitAndDate(t *testing.T) {
	metadata := buildMetadata{Version: "v0.1.0", Commit: "abc123", Date: "2026-11-29T00:00:00Z"}

	got := metadata.String()

	for _, want := range []string{"streamcore-server", "v0.1.0", "abc123", "2026-11-29T00:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Errorf("version output %q does not contain %q", got, want)
		}
	}
}

func TestVersionFlagIsRecognized(t *testing.T) {
	for _, args := range [][]string{{"-version"}, {"--version"}, {"unused", "-version"}} {
		if !versionRequested(args) {
			t.Errorf("versionRequested(%v) = false, want true", args)
		}
	}
	if versionRequested([]string{"serve"}) {
		t.Error("versionRequested recognized a normal invocation as a version request")
	}
}

func TestPrintVersionWritesOneLine(t *testing.T) {
	var out bytes.Buffer

	if err := printVersion(&out); err != nil {
		t.Fatalf("printVersion: %v", err)
	}
	if got := strings.Count(out.String(), "\n"); got != 1 {
		t.Fatalf("newline count = %d, want 1; output %q", got, out.String())
	}
	if !strings.Contains(out.String(), "streamcore-server ") {
		t.Fatalf("output %q does not identify the binary", out.String())
	}
}
