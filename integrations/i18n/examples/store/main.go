// Command store serves a localized sample API on localhost.
package main

import (
	"embed"
	"log"
	"net/http"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/integrations/i18n"
)

//go:embed locales/*
var messages embed.FS

func router() http.Handler {
	catalog, err := i18n.New(i18n.Config{FS: messages, Directory: "locales", DefaultLocale: "en"})
	if err != nil {
		panic(err)
	}
	app := opengo.New(opengo.Config{Renderer: i18n.Renderer(nil)})
	app.Use(catalog.Middleware())
	app.POST("/orders", func(c *opengo.Context) error {
		var order struct {
			Name  string   `json:"name" validate:"required"`
			Items []string `json:"items" validate:"required"`
		}
		if err := c.Bind(&order); err != nil {
			return err
		}
		return c.Success(http.StatusCreated, "order.created", map[string]string{
			"greeting": i18n.T(c, "hello", i18n.Data{"Name": order.Name}),
			"summary":  i18n.Plural(c, "items", len(order.Items)),
		})
	})
	return app
}

func main() {
	srv := &http.Server{Addr: "127.0.0.1:8080", Handler: router(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
