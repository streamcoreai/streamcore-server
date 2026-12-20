package plugin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func stageManifestFixture(t *testing.T, root, folder, fixture string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "manifests", fixture))
	if err != nil {
		t.Fatalf("read fixture %s: %v", fixture, err)
	}
	dir := filepath.Join(root, "plugins", folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create plugin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func TestManifestParsingFixtures(t *testing.T) {
	tests := []struct {
		name         string
		fixture      string
		wantYAMLErr  bool
		wantValidate bool
		wantTool     string
	}{
		{name: "valid dispatch manifest", fixture: "valid-dispatch.yaml", wantValidate: true, wantTool: "alpha.ping"},
		{name: "malformed yaml", fixture: "malformed.yaml", wantYAMLErr: true},
		{name: "semantically invalid manifest", fixture: "invalid-semantics.yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "manifests", tt.fixture))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}

			var manifest Manifest
			err = yaml.Unmarshal(data, &manifest)
			if tt.wantYAMLErr {
				if err == nil {
					t.Fatal("malformed YAML parsed successfully")
				}
				return
			}
			if err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			manifest.Normalize()
			err = manifest.Validate()
			if tt.wantValidate && err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if !tt.wantValidate && err == nil {
				t.Fatal("invalid manifest validated successfully")
			}
			if tt.wantTool != "" {
				if len(manifest.Tools) != 1 || manifest.Tools[0].Name != tt.wantTool {
					t.Fatalf("tools = %+v, want %s", manifest.Tools, tt.wantTool)
				}
			}
		})
	}
}

func TestLoadAllDiscovery(t *testing.T) {
	type pluginFixture struct {
		folder  string
		fixture string
	}
	tests := []struct {
		name      string
		plugins   []pluginFixture
		wantTools []string
	}{
		{
			name:      "valid plugin registers",
			plugins:   []pluginFixture{{folder: "alpha", fixture: "valid-dispatch.yaml"}},
			wantTools: []string{"alpha.ping"},
		},
		{
			name:    "malformed yaml is skipped",
			plugins: []pluginFixture{{folder: "broken", fixture: "malformed.yaml"}},
		},
		{
			name:    "invalid manifest is skipped",
			plugins: []pluginFixture{{folder: "invalid", fixture: "invalid-semantics.yaml"}},
		},
		{
			name:    "missing manifest is skipped",
			plugins: []pluginFixture{{folder: "empty"}},
		},
		{
			name: "malformed plugin does not break valid sibling",
			plugins: []pluginFixture{
				{folder: "broken", fixture: "malformed.yaml"},
				{folder: "alpha", fixture: "valid-dispatch.yaml"},
			},
			wantTools: []string{"alpha.ping"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for _, plugin := range tt.plugins {
				if plugin.fixture == "" {
					if err := os.MkdirAll(filepath.Join(root, "plugins", plugin.folder), 0o755); err != nil {
						t.Fatalf("create empty plugin dir: %v", err)
					}
					continue
				}
				stageManifestFixture(t, root, plugin.folder, plugin.fixture)
			}

			manager := NewManager(root)
			if err := manager.LoadAll(context.Background()); err != nil {
				t.Fatalf("LoadAll: %v", err)
			}
			t.Cleanup(manager.Close)

			tools := manager.Tools()
			if len(tools) != len(tt.wantTools) {
				t.Fatalf("loaded %d tools, want %d: %+v", len(tools), len(tt.wantTools), tools)
			}
			for _, name := range tt.wantTools {
				if _, ok := manager.GetTool(name); !ok {
					t.Errorf("%s did not load", name)
				}
			}
		})
	}
}

func TestLoadAllEmptyDirectories(t *testing.T) {
	t.Run("empty plugin directory", func(t *testing.T) {
		manager := NewManager(t.TempDir())
		if err := manager.LoadAll(context.Background()); err != nil {
			t.Fatalf("LoadAll: %v", err)
		}
		if got := len(manager.Tools()); got != 0 {
			t.Errorf("empty directory loaded %d tools", got)
		}
	})

	t.Run("unset plugin directory", func(t *testing.T) {
		manager := NewManager("")
		if err := manager.LoadAll(context.Background()); err != nil {
			t.Fatalf("LoadAll: %v", err)
		}
		if got := len(manager.Tools()); got != 0 {
			t.Errorf("unset directory loaded %d tools", got)
		}
	})
}

func TestLoadAllConcurrentLookups(t *testing.T) {
	root := t.TempDir()
	stageManifestFixture(t, root, "alpha", "valid-dispatch.yaml")
	manager := NewManager(root)
	t.Cleanup(manager.Close)

	const readers = 8
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					manager.Tools()
					manager.GetTool("alpha.ping")
					manager.SkillsPrompt()
				}
			}
		}()
	}
	defer func() {
		close(stop)
		wg.Wait()
	}()

	if err := manager.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if _, ok := manager.GetTool("alpha.ping"); !ok {
		t.Fatal("alpha.ping did not load")
	}
}
