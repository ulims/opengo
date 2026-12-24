// Package gojson provides an optional JSON codec for opengo.
package gojson

import (
	"io"

	gojson "github.com/goccy/go-json"
	"github.com/ulims/opengo"
)

// Codec implements opengo.JSONCodec with github.com/goccy/go-json.
type Codec struct{}

// Marshal encodes value as JSON.
func (Codec) Marshal(value any) ([]byte, error) {
	return gojson.Marshal(value)
}

// NewDecoder creates a streaming JSON decoder.
func (Codec) NewDecoder(in io.Reader) opengo.JSONDecoder {
	return gojson.NewDecoder(in)
}
