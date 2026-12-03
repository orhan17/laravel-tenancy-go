package tenancy

import (
	"context"
	"path/filepath"

	"go.laravel.com/config"
	"go.laravel.com/storage"
)

// Storage returns the disk of the tenant that ctx runs for: a directory of
// its own under StorageRoot, named by its ID between Prefix and Suffix,
// such as storage/app/tenants/tenant42. Without a tenant, it fails with
// ErrNoTenant.
//
//	disk, err := tenancy.Storage(r)
//	err = disk.Put(r, "invoices/7.pdf", pdf)
func Storage(ctx context.Context) (*storage.Disk, error) {
	tenant := Current(ctx)
	if tenant == nil {
		return nil, ErrNoTenant
	}

	t := from(ctx)
	if err := checkID(tenant.ID); err != nil {
		return nil, err
	}

	return storage.From(ctx).Build(config.LocalDisk{Root: filepath.Join(t.cfg.StorageRoot, t.cfg.Prefix+tenant.ID+t.cfg.Suffix)})
}
