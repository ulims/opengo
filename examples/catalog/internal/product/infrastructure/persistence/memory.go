// Package persistence is an in-memory adapter for the example; a real
// service would use pgx here.
package persistence

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/ulims/opengo/examples/catalog/internal/product/domain"
)

type Memory struct {
	mu    sync.RWMutex
	items map[string]domain.Product
}

func NewMemory() *Memory { return &Memory{items: map[string]domain.Product{}} }

var _ domain.Repository = (*Memory)(nil)

func (m *Memory) Create(_ context.Context, p domain.Product) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[p.ID] = p
	return nil
}

func (m *Memory) Get(_ context.Context, storeID, id string) (domain.Product, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.items[id]
	if !ok || p.StoreID != storeID {
		return domain.Product{}, domain.ErrNotFound
	}
	return p, nil
}

func (m *Memory) List(_ context.Context, storeID string, offset, limit int) ([]domain.Product, int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var all []domain.Product
	for _, p := range m.items {
		if p.StoreID == storeID {
			all = append(all, p)
		}
	}
	slices.SortFunc(all, func(a, b domain.Product) int { return a.CreatedAt.Compare(b.CreatedAt) })
	total := int64(len(all))
	if offset >= len(all) {
		return nil, total, nil
	}
	return all[offset:min(offset+limit, len(all))], total, nil
}

func (m *Memory) Delete(_ context.Context, storeID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.items[id]; !ok || p.StoreID != storeID {
		return domain.ErrNotFound
	}
	delete(m.items, id)
	return nil
}

func (m *Memory) ExistsByName(_ context.Context, storeID, name string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, p := range m.items {
		if p.StoreID == storeID && strings.EqualFold(p.Name, name) {
			return true, nil
		}
	}
	return false, nil
}
