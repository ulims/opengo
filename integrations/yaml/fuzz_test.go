package yaml

import (
	"bytes"
	"testing"
)

func FuzzIntegration(f *testing.F) {
	type record struct {
		Data  []byte `yaml:"data"`
		Count int64  `yaml:"count"`
	}
	f.Add([]byte{}, int64(0))
	f.Add([]byte{0, 1, 255}, int64(9007199254740993))
	codec := Codec{}
	f.Fuzz(func(t *testing.T, data []byte, count int64) {
		if len(data) > 1024 {
			return
		}
		want := record{Data: data, Count: count}
		wire, err := codec.Marshal(&want)
		if err != nil {
			t.Fatal(err)
		}
		var got record
		if err := codec.Unmarshal(wire, &got); err != nil || got.Count != count || !bytes.Equal(got.Data, data) {
			t.Fatalf("round trip: got %+v, want %+v, err %v", got, want, err)
		}
	})
}
