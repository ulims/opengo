package protobuf

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func FuzzIntegration(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 1, 255})
	codec := Codec{}
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > 2048 {
			return
		}
		wire, err := codec.Marshal(wrapperspb.Bytes(payload))
		if err != nil {
			t.Fatal(err)
		}
		var got wrapperspb.BytesValue
		if err := codec.Unmarshal(wire, &got); err != nil || !bytes.Equal(got.GetValue(), payload) {
			t.Fatalf("round trip: got %x, want %x, err %v", got.GetValue(), payload, err)
		}
	})
}
