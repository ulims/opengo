package msgpack

import (
	"testing"
	"unicode/utf8"
)

func FuzzIntegration(f *testing.F) {
	type record struct {
		Name  string `codec:"name"`
		Count int64  `codec:"count"`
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
		if err := codec.Unmarshal(wire, &got); err != nil || got != want {
			t.Fatalf("round trip: got %+v, want %+v, err %v", got, want, err)
		}
	})
}
