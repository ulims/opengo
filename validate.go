package opengo

import (
	"fmt"
	"net/mail"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Validator validates bound input. Return *Error, an error implementing
// FieldErrors() []FieldError, or any error (rendered as a 400 message).
type Validator interface {
	Validate(v any) error
}

// ValidatorFunc adapts a function to Validator, e.g. go-playground:
//
//	v := validator.New()
//	opengo.Config{Validator: opengo.ValidatorFunc(func(x any) error { return v.Struct(x) })}
type ValidatorFunc func(v any) error

// Validate implements Validator.
func (f ValidatorFunc) Validate(v any) error { return f(v) }

// Rule checks one value. param is the text after "=" in the tag.
// Return a non-empty message when the value is invalid.
type Rule func(v reflect.Value, param string) (message string)

// TagValidator is the built-in, dependency-free validator. It reads
// `validate:"..."` tags:
//
//	required          non-zero (strings: non-blank)
//	min=N / max=N     length for strings/slices/maps, value for numbers
//	len=N             exact length
//	oneof=a b c       value in set
//	uuid, email       format checks
//
// Rules other than required are skipped for zero values (implicit
// omitempty). Nested structs use dotted field names. Struct elements of
// top-level slices and arrays use indexed names such as [0].email.
type TagValidator struct {
	mu    sync.RWMutex
	rules map[string]Rule
	cache sync.Map // reflect.Type -> []fieldRules
}

type fieldRules struct {
	index  []int
	name   string
	rules  []ruleRef
	nested bool
}

type ruleRef struct {
	name, param string
}

var defaultValidator = sync.OnceValue(func() *TagValidator { return NewTagValidator() })

// DefaultValidator returns the shared built-in validator.
func DefaultValidator() *TagValidator { return defaultValidator() }

// NewTagValidator returns a validator with the built-in rules.
func NewTagValidator() *TagValidator {
	return &TagValidator{rules: map[string]Rule{
		"min":   ruleMin,
		"max":   ruleMax,
		"len":   ruleLen,
		"oneof": ruleOneOf,
		"uuid":  ruleUUID,
		"email": ruleEmail,
	}}
}

// RegisterRule adds or replaces a named rule.
func (tv *TagValidator) RegisterRule(name string, r Rule) {
	tv.mu.Lock()
	defer tv.mu.Unlock()
	tv.rules[name] = r
}

// Validate implements Validator.
func (tv *TagValidator) Validate(v any) error {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	var fields []FieldError
	switch rv.Kind() {
	case reflect.Struct:
		tv.validateStruct(rv, "", &fields)
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			item := rv.Index(i)
			for item.Kind() == reflect.Pointer {
				item = item.Elem()
			}
			if item.Kind() == reflect.Struct {
				tv.validateStruct(item, "["+strconv.Itoa(i)+"]", &fields)
			}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return ValidationFields("Validation failed", fields...)
}

func (tv *TagValidator) plan(t reflect.Type) []fieldRules {
	if p, ok := tv.cache.Load(t); ok {
		return p.([]fieldRules)
	}
	var plan []fieldRules
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("validate")
		if tag == "-" {
			continue
		}
		fr := fieldRules{index: f.Index, name: fieldName(f)}
		for part := range strings.SplitSeq(tag, ",") {
			part = strings.TrimSpace(part)
			if part == "" || part == "omitempty" {
				continue
			}
			name, param, _ := strings.Cut(part, "=")
			fr.rules = append(fr.rules, ruleRef{name: name, param: param})
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		fr.nested = ft.Kind() == reflect.Struct && ft != timeType
		if len(fr.rules) > 0 || fr.nested {
			plan = append(plan, fr)
		}
	}
	tv.cache.Store(t, plan)
	return plan
}

func (tv *TagValidator) validateStruct(rv reflect.Value, prefix string, out *[]FieldError) {
	for _, fr := range tv.plan(rv.Type()) {
		fv := rv.FieldByIndex(fr.index)
		name := fr.name
		if prefix != "" {
			name = prefix + "." + name
		}
		if msg := tv.check(fv, fr.rules, name); msg != "" {
			code := msg[:strings.IndexByte(msg, '|')]
			*out = append(*out, FieldError{Field: name, Code: code, Message: msg[len(code)+1:]})
			continue
		}
		if fr.nested {
			for fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					break
				}
				fv = fv.Elem()
			}
			if fv.Kind() == reflect.Struct {
				tv.validateStruct(fv, name, out)
			}
		}
	}
}

// check returns "code|message" for the first failing rule.
func (tv *TagValidator) check(fv reflect.Value, rules []ruleRef, name string) string {
	zero := isBlank(fv)
	for _, r := range rules {
		if r.name == "required" {
			if zero {
				return "required|" + name + " is required"
			}
			continue
		}
		if zero {
			continue
		}
		tv.mu.RLock()
		rule := tv.rules[r.name]
		tv.mu.RUnlock()
		if rule == nil {
			panic(fmt.Sprintf("opengo: unknown validation rule %q on field %s", r.name, name))
		}
		v := fv
		for v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		if msg := rule(v, r.param); msg != "" {
			return r.name + "|" + name + " " + msg
		}
	}
	return ""
}

func isBlank(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return strings.TrimSpace(v.String()) == ""
	case reflect.Pointer, reflect.Interface:
		return v.IsNil()
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	}
	return v.IsZero()
}

func fieldName(f reflect.StructField) string {
	for _, tag := range []string{"json", "query", "param", "header"} {
		if name, _, _ := strings.Cut(f.Tag.Get(tag), ","); name != "" && name != "-" {
			return name
		}
	}
	return f.Name
}

func size(v reflect.Value) (float64, bool) {
	switch v.Kind() {
	case reflect.String:
		return float64(utf8.RuneCountInString(v.String())), true
	case reflect.Slice, reflect.Map, reflect.Array:
		return float64(v.Len()), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), false
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint()), false
	case reflect.Float32, reflect.Float64:
		return v.Float(), false
	}
	return 0, false
}

func ruleMin(v reflect.Value, p string) string {
	n, _ := strconv.ParseFloat(p, 64)
	s, isLen := size(v)
	if s >= n {
		return ""
	}
	if isLen {
		return "must be at least " + p + " characters/items long"
	}
	return "must be at least " + p
}

func ruleMax(v reflect.Value, p string) string {
	n, _ := strconv.ParseFloat(p, 64)
	s, isLen := size(v)
	if s <= n {
		return ""
	}
	if isLen {
		return "must be at most " + p + " characters/items long"
	}
	return "must be at most " + p
}

func ruleLen(v reflect.Value, p string) string {
	n, _ := strconv.ParseFloat(p, 64)
	if s, _ := size(v); s == n {
		return ""
	}
	return "must have length " + p
}

func ruleOneOf(v reflect.Value, p string) string {
	opts := strings.Fields(p)
	var s string
	switch v.Kind() {
	case reflect.String:
		s = v.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s = strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s = strconv.FormatUint(v.Uint(), 10)
	default:
		s = fmt.Sprint(v.Interface())
	}
	if slices.Contains(opts, s) {
		return ""
	}
	return "must be one of [" + strings.Join(opts, ", ") + "]"
}

func ruleUUID(v reflect.Value, _ string) string {
	if v.Kind() == reflect.String && IsUUID(v.String()) {
		return ""
	}
	return "must be a valid UUID"
}

func ruleEmail(v reflect.Value, _ string) string {
	if v.Kind() == reflect.String {
		s := v.String()
		if a, err := mail.ParseAddress(s); err == nil && a.Address == s && strings.Contains(s[strings.LastIndexByte(s, '@'):], ".") {
			return ""
		}
	}
	return "must be a valid email address"
}

// IsUUID reports whether s is a canonical 36-char UUID (any version).
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		ch := s[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
				return false
			}
		}
	}
	return true
}
