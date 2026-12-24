// Package http is the product module's transport layer: routes only, no
// business logic. It implements opengo.Module.
package http

import (
	"errors"
	"net/http"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/examples/catalog/internal/product/application/usecase"
	"github.com/ulims/opengo/examples/catalog/internal/product/domain"
)

type Module struct {
	products *usecase.Products
	// Protect is applied to mutating routes (auth + roles).
	Protect []opengo.Middleware
}

func NewModule(products *usecase.Products, protect ...opengo.Middleware) *Module {
	return &Module{products: products, Protect: protect}
}

func (m *Module) Register(r opengo.Router) {
	r.Route("/stores/{storeID}/products", func(r opengo.Router) {
		r.GET("", opengo.Handle(m.products.List)).
			Name("products.list").Summary("List a store's products").Tags("products")
		r.GET("/{productID}", opengo.Handle(m.products.Get)).
			Name("products.get").Summary("Get a product").Tags("products").
			Response(http.StatusNotFound, "Product not found", nil)

		w := r.With(m.Protect...)
		w.POST("", opengo.Handle(m.products.Create, opengo.WithMessage("Product created"))).
			Name("products.create").Summary("Create a product").Tags("products").Security("bearerAuth").
			Response(http.StatusConflict, "A product with this name already exists", nil)
		w.DELETE("/{productID}", opengo.HandleCommand(m.products.Delete, opengo.WithStatus(http.StatusNoContent))).
			Name("products.delete").Summary("Delete a product").Tags("products").Security("bearerAuth")
	})
}

// MapError translates this module's domain errors. Compose module mappers in
// the service's Config.ErrorMapper.
func MapError(err error) *opengo.Error {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return opengo.NotFoundMessage("Product not found")
	case errors.Is(err, domain.ErrDuplicateName):
		return opengo.Conflict(domain.ErrDuplicateName.Error())
	}
	return nil
}
