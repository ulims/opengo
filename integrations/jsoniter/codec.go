// Package jsoniter provides an optional JSON codec for opengo.
package jsoniter

import (
	"io"

	jsoniter "github.com/json-iterator/go"
	"github.com/ulims/opengo"
)

// Codec implements opengo.JSONCodec with github.com/json-iterator/go.
type Codec struct{}

// Marshal encodes value as JSON.
func (Codec) Marshal(value any) ([]byte, error) {
	return jsoniter.ConfigCompatibleWithStandardLibrary.Marshal(value)
}

// NewDecoder creates a streaming JSON decoder.
func (Codec) NewDecoder(in io.Reader) opengo.JSONDecoder {
	return jsoniter.ConfigCompatibleWithStandardLibrary.NewDecoder(in)
}
