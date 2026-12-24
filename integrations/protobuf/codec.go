// Package protobuf provides an opt-in Protocol Buffers codec for opengo.
package protobuf

import (
	"errors"
	"reflect"

	"google.golang.org/protobuf/proto"
)

// Codec encodes and decodes binary Protocol Buffers messages.
type Codec struct{}

// Marshal encodes a proto.Message.
func (Codec) Marshal(v any) ([]byte, error) {
	m, ok := v.(proto.Message)
	if !ok {
		return nil, errors.New("protobuf value must implement proto.Message")
	}
	return proto.Marshal(m)
}

// Unmarshal decodes into a mutable proto.Message or a pointer to a message
// pointer, as used by opengo.Handle with a generated message pointer input.
func (Codec) Unmarshal(data []byte, dst any) error {
	if m, ok := dst.(proto.Message); ok && m.ProtoReflect().IsValid() {
		return proto.Unmarshal(data, m)
	}
	value := reflect.ValueOf(dst)
	if value.Kind() == reflect.Pointer && !value.IsNil() {
		target := value.Elem()
		if target.Kind() == reflect.Pointer {
			message := reflect.New(target.Type().Elem())
			if m, ok := message.Interface().(proto.Message); ok {
				if err := proto.Unmarshal(data, m); err != nil {
					return err
				}
				target.Set(message)
				return nil
			}
		}
	}
	return errors.New("protobuf target must be a mutable proto.Message or a pointer to one")
}
