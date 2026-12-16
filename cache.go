package tenancy

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"go.laravel.com/cache"
)

// CacheKey returns key prefixed for ctx's tenant with Config.CachePrefix
// (tenant_{id}: by default), or key itself when ctx runs as no tenant. Use it
// with a cache store other than the tenancy store:
//
//	plan, ok, err := cache.Get[string](r, tenancy.CacheKey(r, "plan"))
func CacheKey(ctx context.Context, key string) string {
	return cachePrefix(ctx) + key
}

// cachePrefix returns ctx's tenant's cache prefix, or "" for no tenant.
func cachePrefix(ctx context.Context) string {
	id, ok := ID(ctx)
	if !ok {
		return ""
	}

	return strings.ReplaceAll(From(ctx).cfg.CachePrefix, "{id}", id.String())
}

// Path returns p inside ctx's tenant's directory, Config.StoragePrefix
// (tenants/{id} by default), for storage paths, or p itself when ctx runs as
// no tenant. Laravel Go's storage has no hook that prefixes paths, so pass
// tenant files' paths through Path:
//
//	err := storage.Put(r, tenancy.Path(r, "invoices/42.pdf"), pdf)
func Path(ctx context.Context, p string) string {
	id, ok := ID(ctx)
	if !ok {
		return p
	}
	prefix := strings.ReplaceAll(From(ctx).cfg.StoragePrefix, "{id}", id.String())

	return path.Join(prefix, strings.TrimPrefix(p, "/"))
}

// ErrFlushTenantCache is returned when the tenancy cache store is flushed as
// a tenant: the store it wraps can only flush every tenant's values at once.
var ErrFlushTenantCache = errors.New("tenancy: the tenancy cache store can't flush one tenant's values; flush it as no tenant to flush every tenant's")

// cacheStore is the tenancy cache store: a [cache.Store] that keeps its
// values in Config.CacheStore, with every key and lock name prefixed for the
// context's tenant.
type cacheStore struct {
	tenancy *Tenancy
}

var _ cache.PruningStore = (*cacheStore)(nil)

// inner returns the store that keeps the values.
func (s *cacheStore) inner(ctx context.Context) cache.Store {
	return cache.Use(s.tenancy.cfg.CacheStore).Resolve(ctx).Store()
}

func (s *cacheStore) Get(ctx context.Context, key string) ([]byte, error) {
	return s.inner(ctx).Get(ctx, CacheKey(ctx, key))
}

func (s *cacheStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.inner(ctx).Put(ctx, CacheKey(ctx, key), value, ttl)
}

func (s *cacheStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	return s.inner(ctx).CompareAndSwap(ctx, CacheKey(ctx, key), old, value, ttl)
}

func (s *cacheStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	return s.inner(ctx).Increment(ctx, CacheKey(ctx, key), by)
}

func (s *cacheStore) Forget(ctx context.Context, key string) error {
	return s.inner(ctx).Forget(ctx, CacheKey(ctx, key))
}

// Flush flushes the wrapped store as no tenant, and fails as a tenant.
func (s *cacheStore) Flush(ctx context.Context) error {
	if _, ok := Current(ctx); ok {
		return ErrFlushTenantCache
	}

	return s.inner(ctx).Flush(ctx)
}

func (s *cacheStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	return s.inner(ctx).AcquireLock(ctx, CacheKey(ctx, name), owner, ttl)
}

func (s *cacheStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	return s.inner(ctx).ReleaseLock(ctx, CacheKey(ctx, name), owner)
}

func (s *cacheStore) LockOwner(ctx context.Context, name string) (string, error) {
	return s.inner(ctx).LockOwner(ctx, CacheKey(ctx, name))
}

// Prune prunes the wrapped store when it supports pruning.
func (s *cacheStore) Prune(ctx context.Context) error {
	if pruning, ok := s.inner(ctx).(cache.PruningStore); ok {
		return pruning.Prune(ctx)
	}

	return nil
}
