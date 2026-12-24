package opengo

import (
	"context"
	"maps"
	"reflect"
)

// SetValue stores a local value under a non-nil comparable key. String keys
// use the same store as Set.
func (c *Context) SetValue(key, value any) {
	if key, ok := key.(string); ok {
		c.Set(key, value)
		return
	}
	if !reflect.ValueOf(key).Comparable() {
		panic("opengo: SetValue key must be non-nil and comparable")
	}
	if c.keyStore == nil {
		c.keyStore = make(map[any]any, 4)
	}
	c.keyStore[key] = value
}

// GetValue looks up a local value. A nil or noncomparable key reports absence.
func (c *Context) GetValue(key any) (any, bool) {
	if key, ok := key.(string); ok {
		return c.Get(key)
	}
	if !reflect.ValueOf(key).Comparable() {
		return nil, false
	}
	value, ok := c.keyStore[key]
	return value, ok
}

// DeleteValue removes a local value. A nil or noncomparable key has no effect.
func (c *Context) DeleteValue(key any) {
	if key, ok := key.(string); ok {
		c.Delete(key)
		return
	}
	if reflect.ValueOf(key).Comparable() {
		delete(c.keyStore, key)
	}
}

// ValueForKey returns a local value of type T stored with SetValue or Set.
func ValueForKey[T any](c *Context, key any) (T, bool) {
	value, _ := c.GetValue(key)
	typed, ok := value.(T)
	return typed, ok
}

// AsContext returns a context.Context that delegates deadlines, cancellation
// and cancellation errors to the request context. Value consults a shallow
// snapshot of the local store before falling back to the request context.
// The snapshot stays valid after the handler returns.
func (c *Context) AsContext() context.Context {
	ctx := c.Context()
	if len(c.store) == 0 && len(c.keyStore) == 0 {
		return ctx
	}
	return &localContext{Context: ctx, strings: maps.Clone(c.store), keys: maps.Clone(c.keyStore)}
}

type localContext struct {
	context.Context
	strings map[string]any
	keys    map[any]any
}

func (c *localContext) Value(key any) any {
	if name, ok := key.(string); ok {
		if value, found := c.strings[name]; found {
			return value
		}
	} else {
		if !reflect.ValueOf(key).Comparable() {
			return nil
		}
		if value, found := c.keys[key]; found {
			return value
		}
	}
	return c.Context.Value(key)
}
