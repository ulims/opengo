// Package domain holds the product entity, repository port and domain
// errors. It imports nothing from HTTP.
package domain

import (
	"context"
	"errors"
	"time"
)

type Product struct {
	ID         string
	StoreID    string
	Name       string
	PriceMinor int64 // money in minor units, never float
	Currency   string
	CreatedAt  time.Time
}

// Repository is the persistence port.
type Repository interface {
	Create(ctx context.Context, p Product) error
	Get(ctx context.Context, storeID, id string) (Product, error)
	List(ctx context.Context, storeID string, offset, limit int) ([]Product, int64, error)
	Delete(ctx context.Context, storeID, id string) error
	ExistsByName(ctx context.Context, storeID, name string) (bool, error)
}

// Domain errors. The transport layer maps them to HTTP via Config.ErrorMapper.
var (
	ErrNotFound      = errors.New("product not found")
	ErrDuplicateName = errors.New("a product with this name already exists in the store")
)
