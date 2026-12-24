// Package msgpack provides an opt-in MessagePack codec for opengo.
package msgpack

import (
	"errors"

	"github.com/ugorji/go/codec"
)

var handle = new(codec.MsgpackHandle)

// Codec encodes and decodes MessagePack.
type Codec struct{}

// Marshal encodes v as one MessagePack value.
func (Codec) Marshal(v any) ([]byte, error) {
	var out []byte
	err := codec.NewEncoderBytes(&out, handle).Encode(v)
	return out, err
}

// Unmarshal decodes exactly one MessagePack value.
func (Codec) Unmarshal(data []byte, dst any) error {
	dec := codec.NewDecoderBytes(data, handle)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.NumBytesRead() != len(data) {
		return errors.New("trailing data after MessagePack value")
	}
	return nil
}
