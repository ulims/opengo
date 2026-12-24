package opengo

import (
	"context"
	"net/http"
	"reflect"
)

// Responder lets a use-case result render itself (see Page[T]).
type Responder interface {
	Respond(c *Context, status int, message string) error
}

// HandleOption customises a typed handler.
type HandleOption func(*handleOptions)

type handleOptions struct {
	status  int
	message string
}

// WithStatus sets the success status (default: 201 for POST, 200 otherwise).
// With 204 nothing is written.
func WithStatus(status int) HandleOption { return func(o *handleOptions) { o.status = status } }

// WithMessage sets the success envelope message.
func WithMessage(message string) HandleOption {
	return func(o *handleOptions) { o.message = message }
}

// Handle turns a use-case shaped function into a HandlerFunc:
//
//	r.POST("/orders", opengo.Handle(placeOrder.Execute))
//
// where Execute is func(ctx context.Context, in dto.PlaceOrderInput) (dto.Order, error).
// In is bound with Context.Bind (body + param/query/header/form tags) and
// validated; Out is written in the success envelope. Use cases stay free of
// HTTP types — principal and identity are reachable from ctx. In and Out
// also drive the generated OpenAPI document.
func Handle[In, Out any](fn func(ctx context.Context, in In) (Out, error), opts ...HandleOption) HandlerFunc {
	var o handleOptions
	for _, opt := range opts {
		opt(&o)
	}
	inType := reflect.TypeFor[In]()
	skipBind := inType.Kind() == reflect.Struct && inType.NumField() == 0
	h := func(c *Context) error {
		var in In
		if !skipBind {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}
		out, err := fn(c.Context(), in)
		if err != nil {
			return err
		}
		return respond(c, o, out)
	}
	return registerTyped(h, &typedInfo{in: inType, out: reflect.TypeFor[Out](), status: o.status, message: o.message})
}

// HandleNoInput is Handle for endpoints without input (GET /me).
func HandleNoInput[Out any](fn func(ctx context.Context) (Out, error), opts ...HandleOption) HandlerFunc {
	return Handle(func(ctx context.Context, _ struct{}) (Out, error) { return fn(ctx) }, opts...)
}

// HandleCommand is Handle for commands that return only an error.
func HandleCommand[In any](fn func(ctx context.Context, in In) error, opts ...HandleOption) HandlerFunc {
	return Handle(func(ctx context.Context, in In) (Empty, error) { return Empty{}, fn(ctx, in) }, opts...)
}

func defaultStatus(method string, status int) int {
	if status != 0 {
		return status
	}
	if method == http.MethodPost {
		return http.StatusCreated
	}
	return http.StatusOK
}

func respond(c *Context, o handleOptions, out any) error {
	status := defaultStatus(c.Method(), o.status)
	if r, ok := out.(Responder); ok {
		return r.Respond(c, status, o.message)
	}
	if status == http.StatusNoContent {
		return c.NoContent(status)
	}
	return c.Success(status, o.message, out)
}

// HandleCtx is Handle for handlers that also need the request: cookies,
// headers, streaming or c.Set values from middleware. In is still bound and
// validated, Out still rendered in the envelope and both still documented.
//
//	r.POST("/sessions", opengo.HandleCtx(func(c *opengo.Context, in LoginInput) (Session, error) {
//		s, err := auth.Login(c.Context(), in)
//		if err == nil {
//			c.SetCookie(&http.Cookie{Name: "sid", Value: s.Token, HttpOnly: true})
//		}
//		return s, err
//	}))
func HandleCtx[In, Out any](fn func(c *Context, in In) (Out, error), opts ...HandleOption) HandlerFunc {
	var o handleOptions
	for _, opt := range opts {
		opt(&o)
	}
	inType := reflect.TypeFor[In]()
	skipBind := inType.Kind() == reflect.Struct && inType.NumField() == 0
	h := func(c *Context) error {
		var in In
		if !skipBind {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}
		out, err := fn(c, in)
		if err != nil {
			return err
		}
		return respond(c, o, out)
	}
	return registerTyped(h, &typedInfo{in: inType, out: reflect.TypeFor[Out](), status: o.status, message: o.message})
}

// BindAs binds and validates a new T from the request (body, path, query,
// header and form tags, as Context.Bind does):
//
//	in, err := opengo.BindAs[CreateOrder](c)
func BindAs[T any](c *Context) (T, error) {
	var v T
	err := c.Bind(&v)
	return v, err
}
