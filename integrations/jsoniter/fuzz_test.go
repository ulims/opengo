package jsoniter

import (
	"bytes"
	"testing"
	"unicode/utf8"
)

func FuzzIntegration(f *testing.F) {
	type record struct {
		Name  string `json:"name"`
		Count int64  `json:"count"`
	}
	f.Add("opal", int64(0))
	f.Add("café \"quoted\"\n", int64(9007199254740993))
	codec := Codec{}
	f.Fuzz(func(t *testing.T, name string, count int64) {
		if len(name) > 2048 || !utf8.ValidString(name) {
			return
		}
		want := record{Name: name, Count: count}
		wire, err := codec.Marshal(&want)
		if err != nil {
			t.Fatal(err)
		}
		var got record
		if err := codec.NewDecoder(bytes.NewReader(wire)).Decode(&got); err != nil || got != want {
			t.Fatalf("round trip: got %+v, want %+v, err %v", got, want, err)
		}
	})
}
