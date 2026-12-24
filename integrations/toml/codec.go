// Package toml provides an opt-in TOML codec for opengo.
package toml

import "github.com/pelletier/go-toml/v2"

// Codec encodes and decodes TOML.
type Codec struct{}

// Marshal encodes v.
func (Codec) Marshal(v any) ([]byte, error) { return toml.Marshal(v) }

// Unmarshal decodes data into dst.
func (Codec) Unmarshal(data []byte, dst any) error { return toml.Unmarshal(data, dst) }
