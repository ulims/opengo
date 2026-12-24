package opengo

import (
	"fmt"
	"maps"
	"mime"
	"reflect"
	"slices"
	"strings"
)

// Media types for opt-in codecs and pre-encoded responses.
const (
	MIMETOML     = "application/toml"
	MIMEProtobuf = "application/x-protobuf"
	MIMEBSON     = "application/bson"
	MIMEMsgPack  = "application/msgpack"
	MIMEPDF      = "application/pdf"
)

// MediaCodec encodes and decodes a request or response format. Unmarshal
// must treat its input as read-only. Implementations may be used concurrently.
type MediaCodec interface {
	Marshal(v any) ([]byte, error)
	Unmarshal(data []byte, dst any) error
}

func (a *App) configureCodecs(codecs map[string]MediaCodec) {
	if len(codecs) == 0 {
		return
	}
	a.codecs = make(map[string]MediaCodec, len(codecs))
	for name, codec := range codecs {
		mediaType, params, err := mime.ParseMediaType(name)
		if err != nil || len(params) != 0 || !strings.Contains(mediaType, "/") ||
			strings.Contains(mediaType, "*") || codec == nil {
			panic(fmt.Sprintf("opengo: invalid codec registration for %q", name))
		}
		if isJSONType(mediaType) || isXMLType(mediaType) || isYAMLType(mediaType) {
			panic(fmt.Sprintf("opengo: use the built-in JSON, XML or YAML configuration for %q", name))
		}
		switch mediaType {
		case MIMEHTML, MIMEText, "application/x-www-form-urlencoded", "multipart/form-data":
			panic(fmt.Sprintf("opengo: %q is a built-in format", name))
		}
		if _, exists := a.codecs[mediaType]; exists {
			panic(fmt.Sprintf("opengo: duplicate codec registration for %q", mediaType))
		}
		a.codecs[mediaType] = codec
	}
	a.codecOffers = slices.Sorted(maps.Keys(a.codecs))
	a.config.Codecs = a.codecs
}

// Encode writes v using the codec registered for mediaType. For HTML,
// JSON, XML or YAML use the corresponding Context response helper.
func (c *Context) Encode(status int, mediaType string, v any) error {
	mediaType, params, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return Internal("Invalid response media type").WithInternal(err)
	}
	codec := c.app.codecs[mediaType]
	if codec == nil {
		return Internal("Response codec not configured for " + mediaType)
	}
	out, err := codec.Marshal(v)
	if err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	return c.writeBody(status, []string{mime.FormatMediaType(mediaType, params)}, out)
}

func (c *Context) decodeMedia(codec MediaCodec, dst any) error {
	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return Internal("Bind target must be a non-nil pointer")
	}
	body, err := c.bodyFor(false)
	if err != nil {
		return err
	}
	if err := codec.Unmarshal(body, dst); err != nil {
		return Validation("Invalid request body").WithInternal(err)
	}
	return nil
}
