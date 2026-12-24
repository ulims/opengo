// Package sonic provides an optional JSON codec for opengo.
package sonic

import (
	"io"

	"github.com/bytedance/sonic"
	"github.com/ulims/opengo"
)

// Codec implements opengo.JSONCodec with github.com/bytedance/sonic.
type Codec struct{}

// Marshal encodes value as JSON.
func (Codec) Marshal(value any) ([]byte, error) {
	return sonic.ConfigStd.Marshal(value)
}

// NewDecoder creates a streaming JSON decoder.
func (Codec) NewDecoder(in io.Reader) opengo.JSONDecoder {
	return sonic.ConfigStd.NewDecoder(in)
}
