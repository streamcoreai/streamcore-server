package config

import (
	"bytes"
	"fmt"

	"github.com/BurntSushi/toml"
)

// Overlay returns a copy of c with the keys in tomlText set on top of it, in
// the same syntax as config.toml. Keys the text does not mention keep their
// values, and c itself is not touched.
//
// It is how one session gets a prompt or a voice of its own without the
// caller having to rebuild the whole configuration.
//
// The result is validated like a config file, so c should come from Load:
// a Config built by hand lacks the defaults validation expects.
func (c *Config) Overlay(tomlText string) (*Config, error) {
	// Through TOML and back rather than a struct copy: the struct holds maps,
	// and decoding into those would write through to c.
	var encoded bytes.Buffer
	if err := toml.NewEncoder(&encoded).Encode(c); err != nil {
		return nil, fmt.Errorf("copy config: %w", err)
	}
	out := &Config{}
	if _, err := toml.Decode(encoded.String(), out); err != nil {
		return nil, fmt.Errorf("copy config: %w", err)
	}

	metadata, err := toml.Decode(tomlText, out)
	if err != nil {
		return nil, fmt.Errorf("config overlay: %w", err)
	}
	if undecoded := metadata.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("config overlay: unknown key %s", undecoded[0].String())
	}

	if err := out.validateEchoGuard(); err != nil {
		return nil, err
	}
	if err := out.validateRealtime(); err != nil {
		return nil, err
	}
	return out, nil
}
