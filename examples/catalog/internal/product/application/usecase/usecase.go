// Package usecase implements product use cases. Inputs/outputs are plain DTOs
// with binding tags, so opengo.Handle can call them directly.
package usecase

import (
	"context"
	"strings"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/examples/catalog/internal/product/domain"
)

// ---- DTOs

type CreateProductInput struct {
	StoreID    string `param:"storeID" json:"-" validate:"required,uuid"`
	Name       string `json:"name" validate:"required,min=2,max=120"`
	PriceMinor int64  `json:"priceMinor" validate:"required,min=1"`
	Currency   string `json:"currency" validate:"required,oneof=NGN USD GHS KES"`
}

type GetProductInput struct {
	StoreID string `param:"storeID" validate:"required,uuid"`
	ID      string `param:"productID" validate:"required,uuid"`
}

type ListProductsInput struct {
	StoreID string `param:"storeID" validate:"required,uuid"`
	Page    int    `query:"page" validate:"min=1"`
	Limit   int    `query:"limit" validate:"min=1,max=100"`
}

type ProductDTO struct {
	ID         string    `json:"id"`
	StoreID    string    `json:"storeId"`
	Name       string    `json:"name"`
	PriceMinor int64     `json:"priceMinor"`
	Currency   string    `json:"currency"`
	CreatedAt  time.Time `json:"createdAt"`
}

func toDTO(p domain.Product) ProductDTO {
	return ProductDTO{ID: p.ID, StoreID: p.StoreID, Name: p.Name, PriceMinor: p.PriceMinor,
		Currency: p.Currency, CreatedAt: p.CreatedAt}
}

// ---- Use cases

type Products struct {
	repo  domain.Repository
	newID func() string
	now   func() time.Time
}

func NewProducts(repo domain.Repository, newID func() string) *Products {
	return &Products{repo: repo, newID: newID, now: time.Now}
}

func (u *Products) Create(ctx context.Context, in CreateProductInput) (ProductDTO, error) {
	name := strings.TrimSpace(in.Name)
	exists, err := u.repo.ExistsByName(ctx, in.StoreID, name)
	if err != nil {
		return ProductDTO{}, err
	}
	if exists {
		return ProductDTO{}, domain.ErrDuplicateName
	}
	p := domain.Product{
		ID: u.newID(), StoreID: in.StoreID, Name: name,
		PriceMinor: in.PriceMinor, Currency: in.Currency, CreatedAt: u.now().UTC(),
	}
	if err := u.repo.Create(ctx, p); err != nil {
		return ProductDTO{}, err
	}
	return toDTO(p), nil
}

func (u *Products) Get(ctx context.Context, in GetProductInput) (ProductDTO, error) {
	p, err := u.repo.Get(ctx, in.StoreID, in.ID)
	if err != nil {
		return ProductDTO{}, err
	}
	return toDTO(p), nil
}

func (u *Products) List(ctx context.Context, in ListProductsInput) (opengo.Page[ProductDTO], error) {
	if in.Page == 0 {
		in.Page = 1
	}
	if in.Limit == 0 {
		in.Limit = 20
	}
	items, total, err := u.repo.List(ctx, in.StoreID, (in.Page-1)*in.Limit, in.Limit)
	if err != nil {
		return opengo.Page[ProductDTO]{}, err
	}
	out := make([]ProductDTO, len(items))
	for i, p := range items {
		out[i] = toDTO(p)
	}
	return opengo.Page[ProductDTO]{Items: out, Meta: opengo.OffsetPage(in.Page, in.Limit, total)}, nil
}

func (u *Products) Delete(ctx context.Context, in GetProductInput) error {
	return u.repo.Delete(ctx, in.StoreID, in.ID)
}
