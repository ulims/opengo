// Package bson provides an opt-in BSON codec for opengo.
package bson

import "go.mongodb.org/mongo-driver/v2/bson"

// Codec encodes and decodes BSON.
type Codec struct{}

// Marshal encodes v.
func (Codec) Marshal(v any) ([]byte, error) { return bson.Marshal(v) }

// Unmarshal decodes data into dst.
func (Codec) Unmarshal(data []byte, dst any) error { return bson.Unmarshal(data, dst) }
