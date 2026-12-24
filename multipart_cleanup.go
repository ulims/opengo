package opengo

import (
	"log/slog"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
)

type multipartRequest struct {
	request *http.Request
	initial *multipart.Form
}

func (c *Context) replaceRequest(r *http.Request) {
	c.noteMultipart(c.req, c.borrowedForm)
	if c.req.MultipartForm == nil {
		// A replacement can arrive with a form parsed during this request.
		c.ownMultipart(r.MultipartForm)
	}
	c.req, c.borrowedForm = r, r.MultipartForm
	c.limitRawBody(r)
}

func (c *Context) noteMultipart(r *http.Request, initial *multipart.Form) {
	if r.MultipartForm != initial {
		c.ownMultipart(r.MultipartForm)
	}
}

func (c *Context) multipartOwner() *Context {
	// Middleware around a mounted app can still use the form when it returns.
	for c.parent != nil {
		c = c.parent
	}
	return c
}

func (c *Context) ownMultipart(form *multipart.Form) {
	if form == nil {
		return
	}
	owner := c.multipartOwner()
	if !slices.Contains(owner.ownedForms, form) {
		owner.ownedForms = append(owner.ownedForms, form)
	}
}

// Observe a request supplied by net/http middleware until that middleware
// finishes. Its post-handler code can still parse the request.
func (c *Context) observeMultipartRequest(r *http.Request, initial *multipart.Form) {
	mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.EqualFold(strings.TrimSpace(mediaType), "multipart/form-data") {
		owner := c.multipartOwner()
		owner.formRequests = append(owner.formRequests, multipartRequest{request: r, initial: initial})
	}
}

func (c *Context) cleanupMultipart() {
	c.noteMultipart(c.req, c.borrowedForm)
	if c.parent != nil {
		return
	}
	for _, entry := range c.formRequests {
		c.noteMultipart(entry.request, entry.initial)
	}
	for _, form := range c.ownedForms {
		if err := form.RemoveAll(); err != nil {
			c.app.logger.Warn("remove multipart temporary files", slog.Any("error", err))
		}
	}
	clear(c.formRequests)
	c.formRequests = c.formRequests[:0]
	clear(c.ownedForms)
	c.ownedForms = c.ownedForms[:0]
}
