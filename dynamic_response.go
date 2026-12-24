package opengo

import (
	"encoding/xml"
	"fmt"
	"maps"
	"slices"
	"unicode"
)

// H is a dynamic response object. It encodes as a JSON object or as an XML
// map with one element per key.
type H map[string]any

// MarshalXML uses "map" for a top-level H. Nested values can supply an
// enclosing name through EncodeElement.
func (h H) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if start.Name.Local == "H" {
		start.Name.Local = "map"
	}
	keys := slices.Sorted(maps.Keys(h))
	for _, key := range keys {
		if !isMapElementName(key) {
			return fmt.Errorf("invalid XML map element name %q", key)
		}
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	for _, key := range keys {
		if err := e.EncodeElement(h[key], xml.StartElement{Name: xml.Name{Local: key}}); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

func isMapElementName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if r == '_' || unicode.IsLetter(r) {
			continue
		}
		if i > 0 && (r == '.' || r == '-' || unicode.IsDigit(r) || unicode.IsMark(r)) {
			continue
		}
		return false
	}
	return true
}
