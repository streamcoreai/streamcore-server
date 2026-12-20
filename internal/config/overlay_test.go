package config

import (
	"reflect"
	"strings"
	"testing"
)

func exampleConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load("../../config.toml.example")
	if err != nil {
		t.Fatalf("load example: %v", err)
	}
	return cfg
}

func TestOverlaySetsOnlyWhatItNames(t *testing.T) {
	base := exampleConfig(t)
	base.Deepgram.APIKey = "dg-key"
	base.Plugins.Config = map[string]map[string]any{"calendar": {"region": "us"}}

	out, err := base.Overlay(`
[openai]
system_prompt = "You are the front desk."

[cartesia]
voice_id = "voice-123"
`)
	if err != nil {
		t.Fatal(err)
	}
	if out.OpenAI.SystemPrompt != "You are the front desk." || out.Cartesia.VoiceID != "voice-123" {
		t.Fatalf("overlay not applied: prompt %q, voice %q", out.OpenAI.SystemPrompt, out.Cartesia.VoiceID)
	}
	if out.Deepgram.APIKey != "dg-key" || out.OpenAI.Model != base.OpenAI.Model || out.STT.Provider != base.STT.Provider {
		t.Fatal("overlay lost settings it did not mention")
	}
	if base.OpenAI.SystemPrompt == "You are the front desk." {
		t.Fatal("overlay wrote through to the base config")
	}
}

func TestOverlayOfNothingIsAnEqualCopy(t *testing.T) {
	base := exampleConfig(t)
	base.Server.JWTSecret = "secret"
	base.Plugins.Config = map[string]map[string]any{"calendar": {"region": "us"}}

	out, err := base.Overlay("")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(base, out) {
		t.Fatalf("copy differs from the original:\nbase %+v\ncopy %+v", base, out)
	}
}

func TestOverlayDoesNotShareMapsWithTheBase(t *testing.T) {
	base := exampleConfig(t)
	base.Plugins.Config = map[string]map[string]any{"calendar": {"region": "us"}}

	out, err := base.Overlay(`
[plugins.config.calendar]
region = "eu"
`)
	if err != nil {
		t.Fatal(err)
	}
	if out.Plugins.Config["calendar"]["region"] != "eu" {
		t.Fatalf("overlay not applied: %v", out.Plugins.Config)
	}
	if base.Plugins.Config["calendar"]["region"] != "us" {
		t.Fatal("overlay changed a map belonging to the base config")
	}
}

func TestOverlayRejectsAKeyThatDoesNotExist(t *testing.T) {
	_, err := exampleConfig(t).Overlay(`
[openai]
system_promt = "typo"
`)
	if err == nil || !strings.Contains(err.Error(), "system_promt") {
		t.Fatalf("err = %v, want it to name the unknown key", err)
	}
}

func TestOverlayRejectsBrokenTOML(t *testing.T) {
	if _, err := exampleConfig(t).Overlay(`[openai`); err == nil {
		t.Fatal("broken TOML was accepted")
	}
}

func TestOverlayIsValidatedLikeAConfigFile(t *testing.T) {
	_, err := exampleConfig(t).Overlay(`
[realtime]
provider = "nonsense"
`)
	if err == nil {
		t.Fatal("an overlay naming a provider that does not exist was accepted")
	}
}
