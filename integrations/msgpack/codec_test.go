package msgpack

import (
	"bytes"

	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ulims/opengo"
)

type record struct {
	Name string `yaml:"name" toml:"name" bson:"name" codec:"name"`
}

func TestHTTPRoundTrip(t *testing.T) {
	codec := Codec{}
	wire, err := codec.Marshal(&record{Name: "opal"})
	if err != nil {
		t.Fatal(err)
	}
	app := opengo.New(opengo.Config{Codecs: map[string]opengo.MediaCodec{opengo.MIMEMsgPack: codec, "application/x-msgpack": codec}})
	app.POST("/", func(c *opengo.Context) error {
		var got record
		if err := c.Bind(&got); err != nil {
			return err
		}
		return c.Negotiate(http.StatusOK, opengo.Negotiation{Data: &got})
	})
	for _, test := range []struct {
		body        []byte
		requestType string
		status      int
	}{
		{wire, opengo.MIMEMsgPack, http.StatusOK},
		{wire, "application/x-msgpack", http.StatusOK},
		{append(bytes.Clone(wire), 0xc0), opengo.MIMEMsgPack, http.StatusBadRequest},
		{[]byte{0xc1}, opengo.MIMEMsgPack, http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(test.body))
		req.Header.Set("Content-Type", test.requestType)
		req.Header.Set("Accept", opengo.MIMEMsgPack)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != test.status {
			t.Fatalf("status = %d, want %d, body = %q", rec.Code, test.status, rec.Body.Bytes())
		}
		if rec.Code == http.StatusOK {
			var got record
			if err := codec.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Name != "opal" {
				t.Fatalf("decoded response = %q, error = %v", got.Name, err)
			}
		}
	}
}
