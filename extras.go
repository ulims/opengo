package opengo

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// ---------------------------------------------------------------- cookies

// Cookie returns the named request cookie value.
func (c *Context) Cookie(name string) (string, error) {
	ck, err := c.req.Cookie(name)
	if err != nil {
		return "", err
	}
	return ck.Value, nil
}

// SetCookie adds a Set-Cookie header. Zero-value fields get safe defaults:
// Path "/", HttpOnly, SameSite=Lax. Set Secure explicitly behind TLS.
func (c *Context) SetCookie(ck *http.Cookie) {
	if ck.Path == "" {
		ck.Path = "/"
	}
	if ck.SameSite == 0 || ck.SameSite == http.SameSiteDefaultMode {
		ck.SameSite = http.SameSiteLaxMode
	}
	if !ck.HttpOnly && !ck.Partitioned {
		ck.HttpOnly = true
	}
	http.SetCookie(c.res, ck)
}

// DeleteCookie expires a cookie.
func (c *Context) DeleteCookie(name, path string) {
	if path == "" {
		path = "/"
	}
	http.SetCookie(c.res, &http.Cookie{Name: name, Path: path, MaxAge: -1, HttpOnly: true})
}

// ---------------------------------------------------------------- forms

// FormValue returns a form value from the body (urlencoded or multipart).
func (c *Context) FormValue(name string) string {
	value, _ := c.GetPostForm(name)
	return value
}

// PostForm returns the first body form value for name.
func (c *Context) PostForm(name string) string { return c.FormValue(name) }

// DefaultPostForm returns def when the body field is absent or parsing fails.
// An explicitly empty field returns the empty string.
func (c *Context) DefaultPostForm(name, def string) string {
	if value, ok := c.GetPostForm(name); ok {
		return value
	}
	return def
}

// GetPostForm returns the first body form value and reports whether the field
// was supplied, including an explicitly empty value.
func (c *Context) GetPostForm(name string) (string, bool) {
	return firstValue(c.PostFormArray(name))
}

// PostFormArray returns all body form values for name in submission order.
func (c *Context) PostFormArray(name string) []string {
	values, _ := c.GetPostFormArray(name)
	return values
}

// GetPostFormArray returns repeated body values and reports whether the key
// exists. It reports absence when parsing fails.
func (c *Context) GetPostFormArray(name string) ([]string, bool) {
	if err := c.parseForm(); err != nil {
		return nil, false
	}
	values, ok := c.req.PostForm[name]
	return values, ok
}

// PostFormMap returns the first body form value for each bracketed key, such
// as filter[status]. If the form cannot be parsed, the map is empty.
func (c *Context) PostFormMap(name string) map[string]string {
	values, _ := c.GetPostFormMap(name)
	return values
}

// GetPostFormMap returns bracketed body values and reports whether any matched.
// If parsing fails, it returns an empty map and false.
func (c *Context) GetPostFormMap(name string) (map[string]string, bool) {
	if err := c.parseForm(); err != nil {
		return map[string]string{}, false
	}
	values := bracketValues(c.req.PostForm, name)
	return values, len(values) > 0
}

// FormFile returns the first uploaded file for name.
func (c *Context) FormFile(name string) (*multipart.FileHeader, error) {
	if err := c.parseForm(); err != nil {
		return nil, err
	}
	if c.req.MultipartForm == nil || len(c.req.MultipartForm.File[name]) == 0 {
		return nil, invalidParam(name, "required", "file is required")
	}
	return c.req.MultipartForm.File[name][0], nil
}

// MultipartForm returns the parsed multipart form.
func (c *Context) MultipartForm() (*multipart.Form, error) {
	if err := c.parseForm(); err != nil {
		return nil, err
	}
	if c.req.MultipartForm == nil {
		return nil, ErrUnsupportedMedia
	}
	return c.req.MultipartForm, nil
}

// SaveUploadedFile writes fh into dir under name, using os.Root so the write
// can never escape dir. Pass SafeFilename(fh.Filename) or, better, a name
// you generate — never the raw client filename.
func (c *Context) SaveUploadedFile(fh *multipart.FileHeader, dir, name string) error {
	return c.SaveUploadedFileWithMode(fh, dir, name, 0o750)
}

// SaveUploadedFileWithMode applies dirMode to newly created directories,
// subject to the process umask. Existing directories keep their permissions.
// The upload is staged beside its destination through os.Root and replaces
// an existing regular file only after the copy succeeds. Existing file
// permission bits are preserved. Symlink destinations are rejected.
func (c *Context) SaveUploadedFileWithMode(fh *multipart.FileHeader, dir, name string, dirMode os.FileMode) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	return saveUpload(root, name, src)
}

func saveUpload(root *os.Root, name string, src io.Reader) error {
	dir, base := filepath.Split(name)
	if !filepath.IsLocal(name) || base == "" || base == "." || base == ".." {
		return &os.PathError{Op: "save upload", Path: name, Err: os.ErrInvalid}
	}
	if dir != "" {
		parent, err := root.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer parent.Close()
		root = parent
	}

	info, err := root.Lstat(base)
	switch {
	case err == nil && !info.Mode().IsRegular():
		return &os.PathError{Op: "save upload", Path: name, Err: os.ErrInvalid}
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}

	mode := os.FileMode(0o640)
	if info != nil {
		mode = 0o600
	}
	tempName := ".opengo-upload-" + rand.Text()
	for strings.EqualFold(tempName, base) {
		tempName = ".opengo-upload-" + rand.Text()
	}
	dst, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = dst.Close()
			_ = root.Remove(tempName)
		}
	}()
	_, err = io.Copy(dst, src)
	if err == nil && info != nil {
		err = dst.Chmod(info.Mode().Perm())
	}
	if err = errors.Join(err, dst.Close()); err != nil {
		return err
	}
	if err := root.Rename(tempName, base); err != nil {
		return err
	}
	published = true
	return nil
}

// SafeFilename reduces a client-supplied filename to a safe base name
// (letters, digits, '.', '-', '_'; no leading dots; max 128 bytes).
func SafeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)), r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 128 {
		out = out[len(out)-128:]
	}
	if out == "" {
		out = "file"
	}
	return out
}

// ---------------------------------------------------------------- server-sent events

// SSE is a server-sent events stream.
type SSE struct {
	c   *Context
	rc  *http.ResponseController
	err error
}

// SSEvent is one event.
type SSEvent struct {
	ID    string
	Event string
	Data  any // string / []byte written raw; anything else JSON-encoded
	Retry int // reconnection delay in ms (0 = omit)
}

// SSE starts an event stream (headers sent immediately). Loop until
// c.Context().Done() or Send returns an error.
func (c *Context) SSE() *SSE {
	h := c.res.Header()
	h["Content-Type"] = hEventStr
	h["Cache-Control"] = hNoCache
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // nginx: don't buffer
	c.res.WriteHeader(http.StatusOK)
	s := &SSE{c: c, rc: http.NewResponseController(c.res)}
	s.err = s.rc.Flush()
	return s
}

// Send writes and flushes one event.
func (s *SSE) Send(ev SSEvent) error {
	if s.err != nil {
		return s.err
	}
	if err := s.c.Context().Err(); err != nil {
		return err
	}
	var data string
	switch d := ev.Data.(type) {
	case nil:
	case string:
		data = d
	case []byte:
		data = string(d)
	default:
		b := getBuf()
		err := s.c.app.appendValue(b, d)
		data = b.String()
		putBuf(b)
		if err != nil {
			return err
		}
	}
	var w strings.Builder
	if ev.ID != "" {
		w.WriteString("id: " + oneLine(ev.ID) + "\n")
	}
	if ev.Event != "" {
		w.WriteString("event: " + oneLine(ev.Event) + "\n")
	}
	if ev.Retry > 0 {
		w.WriteString("retry: " + strconv.Itoa(ev.Retry) + "\n")
	}
	for line := range strings.SplitSeq(data, "\n") {
		w.WriteString("data: " + strings.TrimSuffix(line, "\r") + "\n")
	}
	w.WriteByte('\n')
	if _, err := io.WriteString(s.c.res, w.String()); err != nil {
		s.err = err
		return err
	}
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.err = err
	}
	return s.err
}

// Comment writes an SSE comment (keep-alive ping).
func (s *SSE) Comment(text string) error {
	if s.err != nil {
		return s.err
	}
	if _, err := fmt.Fprintf(s.c.res, ": %s\n\n", oneLine(text)); err != nil {
		s.err = err
		return err
	}
	_ = s.rc.Flush()
	return nil
}

func oneLine(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}
