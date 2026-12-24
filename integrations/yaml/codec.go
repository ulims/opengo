// Package yaml provides an opt-in YAML codec for opengo.
package yaml

import "github.com/goccy/go-yaml"

// Codec encodes and decodes YAML.
type Codec struct{}

// Marshal encodes v.
func (Codec) Marshal(v any) ([]byte, error) { return yaml.Marshal(v) }

// Unmarshal decodes data into dst.
func (Codec) Unmarshal(data []byte, dst any) error { return yaml.Unmarshal(data, dst) }
