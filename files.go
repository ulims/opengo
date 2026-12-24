package opengo

import (
	"errors"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ErrFileNotFound is returned when a file to serve does not exist.
var ErrFileNotFound = NotFoundMessage("File not found")

// Static serves files under root at prefix. Directories are never listed;
// a directory serves its index.html if present. Symlinks must resolve
// within the configured root.
func (g *RouterGroup) Static(prefix, root string) *Route {
	return g.staticRoute(prefix, func(c *Context) error {
		dir, err := os.OpenRoot(root)
		if err != nil {
			return fileError(err)
		}
		defer dir.Close()
		return c.fileFS(confinedStaticFS{dir.FS()}, c.Param("filepath"), StaticOptions{})
	})
}

// StaticFS serves fsys (os.DirFS, embed.FS, fstest.MapFS…) at prefix.
// The supplied filesystem determines which files are accessible.
func (g *RouterGroup) StaticFS(prefix string, fsys fs.FS) *Route {
	return g.StaticFSWithOptions(prefix, fsys, StaticOptions{})
}

// StaticOptions configures StaticFSWithOptions.
type StaticOptions struct {
	// ListDirectories serves a directory listing when it has no index.html.
	ListDirectories bool
}

// StaticFSWithOptions serves fsys at prefix with the specified file options.
func (g *RouterGroup) StaticFSWithOptions(prefix string, fsys fs.FS, opts StaticOptions) *Route {
	return g.staticRoute(prefix, func(c *Context) error {
		return c.fileFS(fsys, c.Param("filepath"), opts)
	})
}

func (g *RouterGroup) staticRoute(prefix string, h HandlerFunc) *Route {
	return g.GET(strings.TrimSuffix(prefix, "/")+"/{filepath...}", h).Hide()
}

type confinedStaticFS struct{ fs.FS }

func (f confinedStaticFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	// os.Root uses unexported errors for refused lookups such as escaping
	// symlinks. Expose unresolved paths as absent without inspecting error text.
	if err != nil && !errors.Is(err, fs.ErrPermission) {
		return nil, fs.ErrNotExist
	}
	return file, err
}

// StaticFile serves a single file at p.
func (g *RouterGroup) StaticFile(p, file string) *Route {
	return g.GET(p, func(c *Context) error { return c.File(file) }).Hide()
}

// StaticFileFS serves a single file or its directory index from fsys at p.
func (g *RouterGroup) StaticFileFS(p string, fsys fs.FS, name string) *Route {
	return g.GET(p, func(c *Context) error { return c.FileFS(fsys, name) }).Hide()
}

// File serves a file or a directory's index.html from disk. For seekable
// files, net/http handles ranges, conditional requests and content types.
func (c *Context) File(filePath string) error {
	dir, name := filepath.Split(filePath)
	if dir == "" {
		dir = "."
	}
	return c.FileFS(os.DirFS(dir), name)
}

// FileFS cleans name and resolves it relative to fsys. Directories without
// index.html return 404.
func (c *Context) FileFS(fsys fs.FS, name string) error {
	return c.fileFS(fsys, name, StaticOptions{})
}

func (c *Context) fileFS(fsys fs.FS, name string, opts StaticOptions) error {
	name = strings.Trim(path.Clean("/"+name), "/")
	if name == "" {
		name = "."
	}
	if !fs.ValidPath(name) {
		return ErrFileNotFound
	}
	f, err := fsys.Open(name)
	if err != nil {
		return fileError(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fileError(err)
	}
	if st.IsDir() {
		index, err := fsys.Open(path.Join(name, "index.html"))
		if err != nil {
			if opts.ListDirectories && errors.Is(err, fs.ErrNotExist) {
				return c.listDirectory(fsys, name)
			}
			return fileError(err)
		}
		defer index.Close()
		if st, err = index.Stat(); err != nil || st.IsDir() {
			return ErrFileNotFound
		}
		return c.serveContent("index.html", st.ModTime(), index)
	}
	return c.serveContent(path.Base(name), st.ModTime(), f)
}

var directoryTemplate = template.Must(template.New("directory").Parse(
	`<!doctype html><html lang="en"><meta charset="utf-8"><title>Directory listing</title>
<h1>Directory listing</h1><ul>{{range .}}<li><a href="{{.Href}}">{{.Name}}</a></li>{{end}}</ul></html>`))

func (c *Context) listDirectory(fsys fs.FS, name string) error {
	entries, err := fs.ReadDir(fsys, name)
	if err != nil {
		return fileError(err)
	}
	type link struct{ Href, Name string }
	links := make([]link, 0, len(entries))
	base := "/" + strings.Trim(c.req.URL.EscapedPath(), "/")
	base = strings.TrimSuffix(base, "/") + "/"
	for _, entry := range entries {
		n := entry.Name()
		if !fs.ValidPath(n) || n == "." || strings.ContainsAny(n, "/\\") {
			continue
		}
		href := base + url.PathEscape(n)
		if entry.IsDir() {
			n += "/"
			href += "/"
		}
		links = append(links, link{Href: href, Name: n})
	}
	return c.Render(http.StatusOK, hHTML[0], ResponseRendererFunc(func(w io.Writer) error {
		return directoryTemplate.Execute(w, links)
	}))
}

func fileError(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return ErrFileNotFound
	}
	if errors.Is(err, fs.ErrPermission) {
		return Forbidden("Access to this file is not allowed")
	}
	return Internal("Failed to read file").WithInternal(err)
}

func (c *Context) serveContent(name string, mod time.Time, f fs.File) error {
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(c.res, c.req, name, mod, rs)
		return nil
	}
	// Non-seekable fs.File: no Range support, still correct.
	h := c.res.Header()
	if h.Get("Content-Type") == "" {
		if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
			h.Set("Content-Type", ct)
		} else {
			h.Set("Content-Type", "application/octet-stream")
		}
	}
	if !mod.IsZero() {
		h.Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	}
	c.res.WriteHeader(http.StatusOK)
	if c.req.Method == http.MethodHead {
		return nil
	}
	_, err := io.Copy(c.res, f)
	return err
}

// Attachment serves a file as a download named filename (RFC 6266 / 2231
// encoding for non-ASCII names).
func (c *Context) Attachment(filePath, filename string) error {
	c.setDisposition("attachment", filename)
	return c.File(filePath)
}

// Inline serves a file for display in the browser with a suggested name.
func (c *Context) Inline(filePath, filename string) error {
	c.setDisposition("inline", filename)
	return c.File(filePath)
}

func (c *Context) setDisposition(kind, filename string) {
	if v := mime.FormatMediaType(kind, map[string]string{"filename": filename}); v != "" {
		c.res.Header().Set("Content-Disposition", v)
	} else {
		c.res.Header().Set("Content-Disposition", kind)
	}
}
