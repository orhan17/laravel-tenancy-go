package tenancy

import (
	"context"
	"errors"
	"slices"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/log"
	"go.laravel.com/queue"
)

// current is the tenancy of a context: its tenant, or nil in the central
// context, and the central database it started from.
type current struct {
	tenant  *Tenant
	central *db.DB
}

type currentKey struct{}

func currentOf(ctx context.Context) *current {
	cur, _ := ctx.Value(currentKey{}).(*current)

	return cur
}

// Current returns the tenant that ctx runs for, or nil in the central
// context.
func Current(ctx context.Context) *Tenant {
	if cur := currentOf(ctx); cur != nil {
		return cur.tenant
	}

	return nil
}

// ErrNoTenant is the error of tenant-only work in the central context.
var ErrNoTenant = errors.New("tenancy: ctx runs for no tenant; initialize tenancy first")

// Initialize returns a copy of ctx that runs for tenant: each bootstrapper
// makes its part of the application tenant-aware, so the context's queries
// and models use the tenant's database, its log lines and the jobs it
// dispatches carry the tenant's ID, and so on. A ctx that runs for another
// tenant switches to this one.
//
// Initialize doesn't change ctx, so code holding the central context stays
// central. Don't initialize inside a transaction on the central database:
// the tenant's queries can't join it.
func Initialize(ctx context.Context, tenant *Tenant) (context.Context, error) {
	if tenant == nil {
		return nil, errors.New("tenancy: Initialize needs a tenant")
	}

	ctx = Central(ctx)
	central := currentOf(ctx)
	if central == nil {
		central = &current{central: db.From(db.Outside(ctx))}
	}

	if err := dispatch(ctx, InitializingTenancy{Tenant: tenant}); err != nil {
		return nil, err
	}

	ctx = context.WithValue(ctx, currentKey{}, &current{tenant: tenant, central: central.central})
	for _, bootstrapper := range from(ctx).cfg.Bootstrappers {
		var err error
		if ctx, err = bootstrapper.Bootstrap(ctx, tenant); err != nil {
			return nil, err
		}
	}

	if err := dispatch(ctx, TenancyInitialized{Tenant: tenant}); err != nil {
		return nil, err
	}

	return ctx, nil
}

// Run runs fn with a context initialized for tenant, as tenants:migrate and
// queued jobs do.
func Run(ctx context.Context, tenant *Tenant, fn func(ctx context.Context) error) error {
	ctx, err := Initialize(ctx, tenant)
	if err != nil {
		return err
	}

	return fn(ctx)
}

// RunForEach runs fn for each tenant in turn, or for every tenant when
// tenants is empty, and stops at the first error.
func RunForEach(ctx context.Context, tenants []Tenant, fn func(ctx context.Context, tenant *Tenant) error) error {
	if len(tenants) == 0 {
		var err error
		if tenants, err = All(ctx); err != nil {
			return err
		}
	}

	t := from(ctx)
	for i := range tenants {
		tenant := &tenants[i]
		err := Run(ctx, tenant, func(ctx context.Context) error { return fn(ctx, tenant) })
		// Many tenants in a row would hold the server's connections.
		t.release(tenant)
		if err != nil {
			return err
		}
	}

	return nil
}

// Central returns a copy of ctx that runs in the central context: its
// queries use the central database, and each bootstrapper takes back what
// it changed. A ctx that runs for no tenant comes back as it is.
func Central(ctx context.Context) context.Context {
	cur := currentOf(ctx)
	if cur == nil || cur.tenant == nil {
		return ctx
	}

	bootstrappers := from(ctx).cfg.Bootstrappers
	for _, bootstrapper := range slices.Backward(bootstrappers) {
		ctx = bootstrapper.Revert(ctx)
	}

	return context.WithValue(ctx, currentKey{}, &current{central: cur.central})
}

// A Bootstrapper makes part of the application tenant-aware. Bootstrap
// returns a copy of ctx for the tenant, and Revert a copy of a tenant's ctx
// that is central again.
type Bootstrapper interface {
	Bootstrap(ctx context.Context, tenant *Tenant) (context.Context, error)
	Revert(ctx context.Context) context.Context
}

// DatabaseBootstrapper runs the context's queries, models and transactions
// on the tenant's database or schema.
type DatabaseBootstrapper struct{}

func (DatabaseBootstrapper) Bootstrap(ctx context.Context, tenant *Tenant) (context.Context, error) {
	conn, err := from(ctx).connection(ctx, tenant)
	if err != nil {
		return nil, err
	}

	return conn.Context(ctx), nil
}

func (DatabaseBootstrapper) Revert(ctx context.Context) context.Context {
	return currentOf(ctx).central.Context(ctx)
}

// tenantKey is the log value and the hidden job value of the tenant's ID.
const tenantKey = "tenant"

// ContextBootstrapper adds the tenant's ID to the context's log lines, and to
// the jobs it dispatches, which [Job] initializes for the tenant again.
type ContextBootstrapper struct{}

func (ContextBootstrapper) Bootstrap(ctx context.Context, tenant *Tenant) (context.Context, error) {
	return log.WithHidden(log.With(ctx, tenantKey, tenant.ID), tenantKey, tenant.ID), nil
}

func (ContextBootstrapper) Revert(ctx context.Context) context.Context {
	return log.WithoutHidden(log.Without(ctx, tenantKey), tenantKey)
}

// Job is a job middleware that runs a job dispatched for a tenant for that
// tenant again, with its database and the rest:
//
//	func (j SendInvoice) Middleware() []queue.Middleware {
//		return []queue.Middleware{tenancy.Job}
//	}
//
// A job of a tenant that was deleted since is deleted too. A job dispatched
// in the central context runs as it is.
func Job(ctx context.Context, next func(ctx context.Context) error) error {
	id, ok := log.Hidden[string](ctx, tenantKey)
	if !ok || Current(ctx) != nil {
		return next(ctx)
	}

	tenant, err := Find(ctx, id)
	if _, missing := errors.AsType[*NotFoundError](err); missing {
		return queue.Delete()
	}
	if err != nil {
		return err
	}

	return Run(ctx, tenant, next)
}

var _ queue.Middleware = Job

// Events.

// InitializingTenancy is dispatched before tenancy initializes for Tenant,
// in the central context.
type InitializingTenancy struct{ Tenant *Tenant }

// TenancyInitialized is dispatched once tenancy initialized for Tenant, in
// the tenant's context.
type TenancyInitialized struct{ Tenant *Tenant }

// TenantCreated is dispatched once Create created Tenant and its database.
type TenantCreated struct{ Tenant *Tenant }

// TenantDeleted is dispatched once Delete deleted Tenant and its database.
type TenantDeleted struct{ Tenant *Tenant }

// DatabaseCreated is dispatched once the tenant's database or schema exists.
type DatabaseCreated struct{ Tenant *Tenant }

// DatabaseMigrated is dispatched once the tenant migrations ran.
type DatabaseMigrated struct {
	Tenant *Tenant
	// Ran is how many migrations ran.
	Ran int
}

// DatabaseSeeded is dispatched once the tenant seeders ran.
type DatabaseSeeded struct{ Tenant *Tenant }

// DatabaseDeleted is dispatched once the tenant's database or schema is gone.
type DatabaseDeleted struct{ Tenant *Tenant }

func dispatch(ctx context.Context, e any) error {
	return event.Dispatch(ctx, e)
}

// Resolver cache.

const resolverPrefix = "tenancy:"

// remember returns the tenant cached under key, or finds and caches it. The
// cache is the central context's, so a tenant cache store keeps it unprefixed.
func remember(ctx context.Context, key string, find func() (*Tenant, error)) (*Tenant, error) {
	tenant, err := cache.Remember(ctx, resolverPrefix+key, from(ctx).cfg.CacheResolvers, func(ctx context.Context) (Tenant, error) {
		tenant, err := find()
		if err != nil {
			return Tenant{}, err
		}

		return *tenant, nil
	})
	if err != nil {
		return nil, err
	}

	return &tenant, nil
}

func forget(ctx context.Context, key string) error {
	if from(ctx).cfg.CacheResolvers <= 0 {
		return nil
	}

	return cache.Forget(ctx, resolverPrefix+key)
}

func forgetTenant(ctx context.Context, tenant *Tenant) error {
	if err := forget(ctx, "id:"+tenant.ID); err != nil {
		return err
	}

	domains, err := Domains(ctx, tenant)
	if err != nil {
		return err
	}
	for _, domain := range domains {
		if err := forget(ctx, "domain:"+domain.Domain); err != nil {
			return err
		}
	}

	return nil
}
