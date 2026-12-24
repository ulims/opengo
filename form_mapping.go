package opengo

import (
	"errors"
	"fmt"
	"mime/multipart"
	"reflect"
	"slices"
	"strings"
)

func isFormType(contentType string) bool {
	return contentType == "application/x-www-form-urlencoded" || contentType == "multipart/form-data"
}

// BindForm binds a URL-encoded or multipart request body with advanced form
// mapping, then validates dst. Use form:"-" to exclude a field. Untagged
// exported fields use their Go names. Query parameters are not read.
func (c *Context) BindForm(dst any) error {
	if !isFormType(c.ContentType()) {
		return ErrUnsupportedMedia
	}
	if err := c.parseForm(); err != nil {
		return err
	}
	if err := c.mapAdvancedRequestForm(dst); err != nil {
		return err
	}
	return c.Validate(dst)
}

func (c *Context) mapRequestForm(dst any) error {
	if c.app.config.AdvancedFormMapping {
		return c.mapAdvancedRequestForm(dst)
	}
	return bindTaggedSources(c, dst, srcForm)
}

func (c *Context) mapAdvancedRequestForm(dst any) error {
	var files map[string][]*multipart.FileHeader
	if form := c.req.MultipartForm; form != nil {
		files = form.File
	}
	return (&formMapper{values: c.req.PostForm, files: files, tag: "form", request: true}).bind(dst)
}

func (c *Context) mapQuery(dst any) error {
	if !c.app.config.AdvancedFormMapping {
		return bindTaggedSources(c, dst, srcQuery)
	}
	return (&formMapper{values: c.QueryValues(), tag: "query", request: true}).bind(dst)
}

// MapFormWithTag maps values into a struct pointer or a map of string
// keys to strings or string slices. An empty tag uses "form". Untagged
// fields use their Go names, and nested structs read from the same keys.
// A nil nested pointer is assigned only if a value or default binds.
// Scalar map entries use the last value, and slice entries are copied.
// This function does not perform validation.
func MapFormWithTag(dst any, values map[string][]string, tag string) error {
	if tag == "" {
		tag = "form"
	}
	return (&formMapper{values: values, tag: tag}).bind(dst)
}

type formMapper struct {
	values  map[string][]string
	files   map[string][]*multipart.FileHeader
	tag     string
	request bool
	fields  []FieldError
}

func (m *formMapper) bind(dst any) error {
	value := reflect.ValueOf(dst)
	if value.Kind() == reflect.Map {
		return bindFormMap(value, m.values)
	}
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return Internal("Form target must be a non-nil struct or map pointer, or an initialized map")
	}
	value = value.Elem()
	if value.Kind() == reflect.Map {
		return bindFormMap(value, m.values)
	}
	t := value.Type()
	var pointers []reflect.Type
	for t.Kind() == reflect.Pointer {
		if slices.Contains(pointers, t) {
			return Internal("Form target has a recursive pointer type")
		}
		pointers = append(pointers, t)
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return Internal("Form target must point to a struct or map")
	}
	m.bindStruct(value, nil)
	if len(m.fields) > 0 {
		return ValidationFields("Invalid request parameters", m.fields...)
	}
	return nil
}

func bindFormMap(dst reflect.Value, input map[string][]string) error {
	elem := dst.Type().Elem()
	multi := elem.Kind() == reflect.Slice && elem.Elem().Kind() == reflect.String
	if dst.Type().Key().Kind() != reflect.String || (!multi && elem.Kind() != reflect.String) {
		return Internal("Form map target must have string keys and string or string slice values")
	}
	if dst.IsNil() {
		if !dst.CanSet() {
			return Internal("Pass a pointer to initialize a nil form map")
		}
		dst.Set(reflect.MakeMapWithSize(dst.Type(), len(input)))
	}
	for name, values := range input {
		key := reflect.ValueOf(name).Convert(dst.Type().Key())
		if multi {
			value := reflect.Zero(elem)
			if values != nil {
				value = reflect.MakeSlice(elem, len(values), len(values))
				for i, s := range values {
					value.Index(i).SetString(s)
				}
			}
			dst.SetMapIndex(key, value)
		} else if len(values) > 0 {
			dst.SetMapIndex(key, reflect.ValueOf(values[len(values)-1]).Convert(elem))
		}
	}
	return nil
}

var fileHeaderType = reflect.TypeFor[multipart.FileHeader]()

func (m *formMapper) bindStruct(value reflect.Value, path []reflect.Type) bool {
	t := value.Type()
	if slices.Contains(path, t) {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer:
		if elem := t.Elem().Kind(); elem != reflect.Pointer && elem != reflect.Struct {
			return false
		}
		path = append(path, t)
		if !value.IsNil() {
			return m.bindStruct(value.Elem(), path)
		}
		if !value.CanSet() {
			return false
		}
		child := reflect.New(t.Elem())
		if !m.bindStruct(child.Elem(), path) {
			return false
		}
		value.Set(child)
		return true
	case reflect.Struct:
		if t == timeType || t == fileHeaderType {
			return false
		}
	default:
		return false
	}
	path = append(path, t)
	bound := false
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if m.bindField(value.Field(i), f, path) {
			bound = true
		}
	}
	return bound
}

func (m *formMapper) bindField(value reflect.Value, field reflect.StructField, path []reflect.Type) bool {
	tag := m.tag
	raw, explicit := field.Tag.Lookup(tag)
	if m.request && tag == "query" && !explicit {
		if field.Tag.Get("param") != "" || field.Tag.Get("uri") != "" || field.Tag.Get("header") != "" {
			return false
		}
		tag = "form"
		raw, explicit = field.Tag.Lookup(tag)
	}
	name, _, _ := strings.Cut(raw, ",")
	if name == "-" || m.request && !explicit && hasBindTag(field) {
		return false
	}
	name, opts := bindingTag(field, tag)
	opts.advanced = true
	if name == "" {
		name = field.Name
	}
	embeddedStruct := field.Anonymous && !explicit &&
		(value.Kind() == reflect.Struct || value.Kind() == reflect.Pointer && value.Type().Elem().Kind() == reflect.Struct)
	if value.CanSet() && !embeddedStruct {
		if files := m.files[name]; len(files) > 0 {
			err := setFormFiles(value, files)
			if err != nil {
				m.fields = append(m.fields, bindingFieldError(name, err))
			}
			return err == nil
		}
		values := m.values[name]
		fromDefault := len(values) == 0 && opts.hasDefault && value.IsZero()
		if fromDefault {
			values = []string{opts.defaultValue}
		}
		if len(values) > 0 {
			err := setField(value, values, opts, fromDefault)
			if err != nil {
				m.fields = append(m.fields, bindingFieldError(name, err))
			}
			return err == nil
		}
	}
	return m.bindStruct(value, path)
}

func setFormFiles(dst reflect.Value, files []*multipart.FileHeader) error {
	switch dst.Type() {
	case fileHeaderPtr:
		dst.Set(reflect.ValueOf(files[0]))
		return nil
	case fileHeaderType:
		dst.Set(reflect.ValueOf(*files[0]))
		return nil
	}
	t := dst.Type()
	if (t.Kind() != reflect.Slice && t.Kind() != reflect.Array) ||
		(t.Elem() != fileHeaderType && t.Elem() != fileHeaderPtr) {
		return errors.New("cannot hold a multipart file")
	}
	var out reflect.Value
	if t.Kind() == reflect.Array {
		if len(files) != t.Len() {
			return fmt.Errorf("must contain exactly %d files", t.Len())
		}
		out = reflect.New(t).Elem()
	} else {
		out = reflect.MakeSlice(t, len(files), len(files))
	}
	for i, f := range files {
		if t.Elem() == fileHeaderPtr {
			out.Index(i).Set(reflect.ValueOf(f))
		} else {
			out.Index(i).Set(reflect.ValueOf(*f))
		}
	}
	dst.Set(out)
	return nil
}
