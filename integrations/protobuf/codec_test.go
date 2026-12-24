package protobuf

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ulims/opengo"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestHTTPRoundTrip(t *testing.T) {
	codec := Codec{}
	wire, err := codec.Marshal(&wrapperspb.StringValue{Value: "opal"})
	if err != nil {
		t.Fatal(err)
	}
	app := opengo.New(opengo.Config{Codecs: map[string]opengo.MediaCodec{opengo.MIMEProtobuf: codec, "application/protobuf": codec}})
	app.POST("/", func(c *opengo.Context) error {
		var got wrapperspb.StringValue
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
		{wire, opengo.MIMEProtobuf, http.StatusOK},

		{[]byte{0xff}, opengo.MIMEProtobuf, http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(test.body))
		req.Header.Set("Content-Type", test.requestType)
		req.Header.Set("Accept", opengo.MIMEProtobuf)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != test.status {
			t.Fatalf("status = %d, want %d, body = %q", rec.Code, test.status, rec.Body.Bytes())
		}
		if rec.Code == http.StatusOK {
			var got wrapperspb.StringValue
			if err := codec.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Value != "opal" {
				t.Fatalf("decoded response = %q, error = %v", got.Value, err)
			}
		}
	}
}

func TestTypedHandlerAcceptsEmptyMessage(t *testing.T) {
	app := opengo.New(opengo.Config{Codecs: map[string]opengo.MediaCodec{opengo.MIMEProtobuf: Codec{}}})
	app.POST("/", opengo.Handle(func(_ context.Context, msg *wrapperspb.StringValue) (string, error) {
		if msg == nil {
			t.Error("message was not initialized")
		}
		return msg.GetValue(), nil
	}))
	req := httptest.NewRequest(http.MethodPost, "/", http.NoBody)
	req.Header.Set("Content-Type", opengo.MIMEProtobuf)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.Bytes())
	}
}
