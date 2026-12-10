package tenancy

import (
	"context"
	"errors"
	"time"

	"go.laravel.com/cache"
)

// TenantStore is the name of the cache store that keeps each tenant's values
// apart. Make it the default store with CACHE_STORE=tenant, and every cache
// call of a tenant's context reads and writes that tenant's keys, while the
// central context reads and writes its own. The values live in the store
// that TENANCY_CACHE_STORE names.
const TenantStore = "tenant"

// tenantStore puts the tenant's prefix in front of each key, and keeps the
// values in another store.
type tenantStore struct {
	base string
}

func (s tenantStore) store(ctx context.Context) cache.Store {
	return cache.Use(s.base).Resolve(ctx).Store()
}

// key puts the prefix of ctx's tenant, if any, in front of key. Tenant IDs
// can't hold a colon, so two tenants' prefixes never run into each other.
func (s tenantStore) key(ctx context.Context, key string) string {
	if tenant := Current(ctx); tenant != nil {
		return "tenant:" + tenant.ID + ":" + key
	}

	return key
}

func (s tenantStore) Get(ctx context.Context, key string) ([]byte, error) {
	return s.store(ctx).Get(ctx, s.key(ctx, key))
}

func (s tenantStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.store(ctx).Put(ctx, s.key(ctx, key), value, ttl)
}

func (s tenantStore) CompareAndSwap(ctx context.Context, key string, old, value []byte, ttl time.Duration) (bool, error) {
	return s.store(ctx).CompareAndSwap(ctx, s.key(ctx, key), old, value, ttl)
}

func (s tenantStore) Increment(ctx context.Context, key string, by int64) (int64, bool, error) {
	return s.store(ctx).Increment(ctx, s.key(ctx, key), by)
}

func (s tenantStore) Forget(ctx context.Context, key string) error {
	return s.store(ctx).Forget(ctx, s.key(ctx, key))
}

// ErrFlushTenantCache is the error of flushing the tenant store for one
// tenant, which would flush every tenant's values.
var ErrFlushTenantCache = errors.New("tenancy: flushing the tenant cache store in a tenant's context would flush every tenant's values; forget the tenant's keys instead")

// Flush flushes the whole underlying store in the central context. A
// tenant's keys share the store with the others', so flushing them alone
// fails with ErrFlushTenantCache.
func (s tenantStore) Flush(ctx context.Context) error {
	if Current(ctx) != nil {
		return ErrFlushTenantCache
	}

	return s.store(ctx).Flush(ctx)
}

func (s tenantStore) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	return s.store(ctx).AcquireLock(ctx, s.key(ctx, name), owner, ttl)
}

func (s tenantStore) ReleaseLock(ctx context.Context, name, owner string) (bool, error) {
	return s.store(ctx).ReleaseLock(ctx, s.key(ctx, name), owner)
}

func (s tenantStore) LockOwner(ctx context.Context, name string) (string, error) {
	return s.store(ctx).LockOwner(ctx, s.key(ctx, name))
}

var _ cache.Store = tenantStore{}
