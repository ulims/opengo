// Package playground adapts go-playground/validator to opengo.
package playground

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/ulims/opengo"
)

// Validator validates structs with go-playground and reports failures as
// opengo field errors. Construct it with New.
type Validator struct {
	engine *validator.Validate
}

// New creates a validator for tag. Pass "binding" to reuse Gin validation
// tags. An empty tag uses "validate". Configure custom rules through Engine
// before serving requests.
func New(tag string) *Validator {
	if tag == "" {
		tag = "validate"
	}
	engine := validator.New()
	engine.SetTagName(tag)
	engine.RegisterTagNameFunc(func(f reflect.StructField) string {
		for _, tag := range []string{"json", "query", "param", "uri", "header", "form"} {
			name, _, _ := strings.Cut(f.Tag.Get(tag), ",")
			if name != "" && name != "-" {
				return name
			}
		}
		return f.Name
	})
	return &Validator{engine: engine}
}

// Engine exposes the underlying validator for startup configuration, such
// as registering custom field rules and struct-level rules.
func (v *Validator) Engine() *validator.Validate { return v.engine }

// Validate implements opengo.Validator. Struct elements in a top-level array
// or slice are validated individually.
func (v *Validator) Validate(input any) error {
	rv := indirect(reflect.ValueOf(input))
	var fields []opengo.FieldError
	switch rv.Kind() {
	case reflect.Struct:
		if err := v.validateStruct(rv, "", &fields); err != nil {
			return err
		}
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			if err := v.validateStruct(indirect(rv.Index(i)), "["+strconv.Itoa(i)+"].", &fields); err != nil {
				return err
			}
		}
	}
	if len(fields) > 0 {
		return opengo.ValidationFields("Validation failed", fields...)
	}
	return nil
}

func indirect(value reflect.Value) reflect.Value {
	for value.Kind() == reflect.Pointer {
		value = value.Elem()
	}
	return value
}

var timestampType = reflect.TypeFor[time.Time]()

func (v *Validator) validateStruct(rv reflect.Value, prefix string, fields *[]opengo.FieldError) error {
	if rv.Kind() != reflect.Struct || rv.Type().ConvertibleTo(timestampType) {
		return nil
	}
	err := v.engine.Struct(rv.Interface())
	if err == nil {
		return nil
	}
	var failures validator.ValidationErrors
	if !errors.As(err, &failures) {
		return opengo.Internal("Invalid validation target").WithInternal(err)
	}
	for _, failure := range failures {
		name := failure.Namespace()
		if rv.Type().Name() != "" {
			name = strings.TrimPrefix(name, rv.Type().Name()+".")
		}
		name = prefix + name
		*fields = append(*fields, opengo.FieldError{
			Field:   name,
			Code:    failure.Tag(),
			Message: name + " failed " + failure.Tag() + " validation",
		})
	}
	return nil
}
