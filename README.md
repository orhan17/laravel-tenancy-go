# Tenancy for Laravel Go

A port of [stancl/tenancy](https://github.com/archtechx/tenancy) to [Laravel Go](https://laravel.com/go): multi-tenancy for your application, with a database for each tenant, a PostgreSQL schema for each tenant, or every tenant in one database.

- Tenants and their domains in the central database, in the same `tenants` and `domains` tables as the PHP package
- A database for each new tenant, created, migrated and seeded for you on SQLite, PostgreSQL, MySQL or MariaDB, or a schema for each tenant on PostgreSQL
- Middleware that identifies the tenant by domain, subdomain, path, header, query string or cookie, and keeps tenant routes and central routes apart
- Tenancy lives in the request's context: queries and models run on the tenant's database, its cache keys get the tenant's prefix, and its log lines and queued jobs carry its ID
- A disk for each tenant's files, and jobs that run for the tenant that dispatched them
- Single-database tenancy with a `tenant_id` column, a query scope that hides other tenants' rows, and a hook that fills the column
- `tenants:list`, `tenants:migrate`, `tenants:migrate-fresh` and `tenants:seed` commands, events for each step, and an optional resolver cache
- A failed `Create` undoes what it did, and never takes over or drops a database that already existed

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-tenancy-go
```

List the package in `bootstrap/app.go` with the tenant migrations and the database drivers your application uses:

```go
import tenancy "github.com/orhan17/laravel-tenancy-go"

Packages: []laravel.Package{tenancy.New(func(cfg *tenancy.Config) {
	cfg.Drivers = []db.Driver{postgres.Driver}
	cfg.Migrations = tenant.Migrations // your tenant migrations, such as posts and orders
	cfg.Seeders = tenant.Seeders
})},
```

The package adds the central `tenants` and `domains` migrations to your application's own, so `laravel migrate` creates them. Your application's migrations run on the central database; `cfg.Migrations` run on each tenant's.

To make the cache tenant-aware, use the `tenant` cache store and name the store it keeps values in:

```dotenv
CACHE_STORE=tenant
TENANCY_CACHE_STORE=redis
```

## Creating tenants

```go
tenant := &tenancy.Tenant{ID: "acme"} // or leave ID empty for a UUID
tenant.Set("plan", "pro")

err := tenancy.Create(ctx, tenant, "acme.com", "acme") // a domain and a subdomain
```

`Create` stores the tenant and its domains, then creates its database (`tenantacme` by default), runs the tenant migrations on it and, with `SeedOnCreate`, the tenant seeders. If a step fails, it deletes what it created and returns the error. A tenant whose database already exists fails with `ErrDatabaseExists` and leaves that database alone.

Other attributes live in the tenant's JSON `data` column, as in the PHP package, through `Get`, `Set` and `Save`. A `tenancy_db_name` attribute names the tenant's database instead of the prefix, ID and suffix. Names may only hold letters, digits, `-` and `_`, since they end up in file paths and SQL.

```go
tenant, err := tenancy.Find(ctx, "acme")
tenant, err = tenancy.FindByDomain(ctx, "acme.com")
tenants, err := tenancy.All(ctx)

err = tenancy.AddDomain(ctx, tenant, "shop.acme.com") // *DomainTakenError (422) if another tenant has it
err = tenancy.RemoveDomain(ctx, "acme.com")
err = tenancy.Delete(ctx, tenant)                     // drops its database, then its domains and row
```

A tenant that doesn't exist is a `*NotFoundError`, which answers 404 when a handler fails with it.

## Identifying tenants

Put an identification middleware in front of your tenant routes:

```go
API: func(route *routing.Router, _ *config.Config) {
	route.Middleware(tenancy.PreventCentralAccess{}, tenancy.ByDomain()).Get("/posts", controllers.Posts)
	route.Middleware(tenancy.CentralOnly{}).Post("/signup", controllers.Signup)
},
```

| Middleware | Finds the tenant by |
|---|---|
| `ByDomain()` | the whole host, such as `acme.com` |
| `BySubdomain()` | one label under a central domain, such as `acme` of `acme.example.com` |
| `ByDomainOrSubdomain()` | the subdomain on central domains, the whole host elsewhere |
| `ByPath()` | the route's `{tenant}` parameter, such as `/{tenant}/dashboard` |
| `ByRequestData()` | the `X-Tenant` header, then the `tenant` query parameter, then the `tenant` cookie |

A request whose tenant isn't found gets a 404. `.Universal()`, such as `tenancy.ByDomain().Universal()`, lets requests for the central domains through in the central context, so one route serves both. `PreventCentralAccess` answers 404 on the central domains, and `CentralOnly` answers 404 everywhere else.

The central domains come from `TENANCY_CENTRAL_DOMAINS`, separated by commas, and default to `APP_URL`'s host.

## The tenant's context

Identification initializes tenancy in the request's context, and everything that takes that context follows:

```go
func Posts(r *web.Request) *web.Response {
	tenant := tenancy.Current(r) // nil in the central context

	posts, err := model.Query[models.Post]().Get(r) // the tenant's database
	cache.Put(r, "views", 1, time.Hour)            // the key tenant_acme_views
	slog.InfoContext(r, "listed posts")            // tenant=acme in the log line
	queue.Dispatch(r, jobs.SendReport{})           // runs for acme with tenancy.Job
	// ...
}
```

Outside a request, initialize it yourself:

```go
ctx, err := tenancy.Initialize(ctx, tenant)

err = tenancy.Run(ctx, tenant, func(ctx context.Context) error { ... })
err = tenancy.RunForEach(ctx, nil, func(ctx context.Context, tenant *tenancy.Tenant) error { ... }) // every tenant

central := tenancy.Central(ctx) // back to the central database
```

`Initialize` returns a new context and leaves the one you pass alone, so code that holds the central context stays central. `Find`, `Create` and the other tenant functions always work on the central database, from any context.

Don't initialize tenancy inside a transaction on the central database: the tenant's queries can't join it.

### Bootstrappers

Each `Bootstrapper` makes one part of the application tenant-aware: `Bootstrap` returns a context for the tenant, and `Revert` takes the change back.

- `DatabaseBootstrapper` binds the context to the tenant's database. Each tenant gets its own connection pool of `MaxConnections` (5 by default), opened the first time it's needed.
- `ContextBootstrapper` adds the tenant's ID to log lines and to the jobs the context dispatches.

Setting `cfg.Bootstrappers` replaces both, so list them when you add your own:

```go
cfg.Bootstrappers = []tenancy.Bootstrapper{tenancy.DatabaseBootstrapper{}, tenancy.ContextBootstrapper{}, search.Bootstrapper{}}
```

### Storage

```go
disk, err := tenancy.Storage(r) // storage/app/tenants/tenantacme
err = disk.Put(r, "invoices/7.pdf", pdf)
```

`TENANCY_STORAGE_ROOT` moves the tenants' directories. In the central context, `Storage` fails with `ErrNoTenant`.

### Queued jobs

Add the `Job` middleware to jobs that tenants dispatch:

```go
func (SendReport) Middleware() []queue.Middleware {
	return []queue.Middleware{tenancy.Job}
}
```

The worker runs the job for the tenant it was dispatched for, and deletes jobs of tenants that were deleted since. Jobs dispatched in the central context run centrally.

### Cache

With `CACHE_STORE=tenant`, keys and locks get a `tenant_<id>_` prefix in a tenant's context, and none in the central one. Flushing the cache in a tenant's context fails with `ErrFlushTenantCache`, since the tenants share one store: forget the tenant's keys instead.

## Schemas and single-database tenancy

`TENANCY_DATABASE` picks how tenants keep their data:

| Mode | Tenant data lives in |
|---|---|
| `separate` (default) | a database of its own, next to the central one: a file for SQLite, a database for PostgreSQL, MySQL and MariaDB |
| `schema` | a schema of its own in the central PostgreSQL database, through `search_path` |
| `shared` | the central database, in rows with a `tenant_id` column |

Tenant databases copy `DATABASE_URL`, or `TENANCY_TEMPLATE_URL`, with their own database name. `cfg.DatabaseFor` returns a tenant's database configuration yourself, such as one on another server.

In `shared` mode, give the models a `TenantID` column, fill it with a `Creating` hook and query with the scope:

```go
func (p *Post) Creating(ctx context.Context) error {
	return tenancy.Fill(ctx, &p.TenantID)
}

posts, err := tenancy.Query[models.Post](r).Get(r)
posts, err = model.Query[models.Post]().Scope(tenancy.Scope[models.Post](r)).WhereEq("published", true).Get(r)
```

In the central context the scope returns no rows, so a query that forgot to initialize tenancy can't read every tenant's data, and `Fill` fails with `ErrNoTenant` for a row without a tenant.

## Commands

```shell
laravel tenants:list
laravel tenants:migrate --tenants=acme,globex
laravel tenants:migrate-fresh --tenants=acme
laravel tenants:seed
```

Without `--tenants`, a command works on every tenant.

## Events

`InitializingTenancy`, `TenancyInitialized`, `TenantCreated`, `TenantDeleted`, `DatabaseCreated`, `DatabaseMigrated` (with how many migrations ran), `DatabaseSeeded` and `DatabaseDeleted` are dispatched with the tenant, so listeners can, for example, provision a tenant's search index when it's created.

## Configuration

| Variable | Default | |
|---|---|---|
| `TENANCY_CENTRAL_DOMAINS` | `APP_URL`'s host | central domains, separated by commas |
| `TENANCY_DATABASE` | `separate` | `separate`, `schema` or `shared` |
| `TENANCY_DB_PREFIX` | `tenant` | before the tenant's ID in its database name |
| `TENANCY_DB_SUFFIX` | | after it |
| `TENANCY_TEMPLATE_URL` | `DATABASE_URL` | the database URL tenant databases copy |
| `TENANCY_CACHE_STORE` | `CACHE_STORE` | the store the `tenant` cache store keeps values in |
| `TENANCY_STORAGE_ROOT` | `storage/app/tenants` | the directory of the tenants' files |
| `TENANCY_RESOLVER_CACHE_TTL` | `0` (off) | seconds to cache which tenant a domain or ID belongs to |

In code, `tenancy.Config` also has `Drivers`, `MaxConnections`, `Migrations`, `Seeders`, `CreateDatabase`, `MigrateOnCreate`, `SeedOnCreate`, `Bootstrappers` and `DatabaseFor`.

## Testing

Create tenants in your tests as in your application. With `laraveltest.RefreshDatabase`, the central database rolls back after each test, but tenant databases are real: put the central SQLite database in `t.TempDir()` so the tenants' files go with it.

```go
client := laraveltest.New(t, options, laraveltest.Env(map[string]string{
	"DATABASE_URL": "sqlite:" + filepath.Join(t.TempDir(), "central.sqlite"),
}), laraveltest.RefreshDatabase)

acme := &tenancy.Tenant{ID: "acme"}
if err := tenancy.Create(client.Context(), acme, "acme.com"); err != nil {
	t.Fatal(err)
}

client.Get("http://acme.com/api/posts").AssertOK()
```

The package's own tests run on SQLite, and on PostgreSQL and MySQL when `TENANCY_TEST_POSTGRES_URL` and `TENANCY_TEST_MYSQL_URL` are set.

## Differences from the Laravel package

- Tenancy lives in a `context.Context` instead of global state. The database and cache follow the context on their own; storage goes through `tenancy.Storage`, and queued jobs need the `tenancy.Job` middleware.
- Single-database tenancy uses an explicit scope and hook, since Laravel Go has no global scopes.
- Not ported: resource syncing between the central and tenant databases, tenant asset routes and storage symlinks, impersonation tokens, the Redis and filesystem bootstrappers, maintenance mode for a tenant, pending tenants, PostgreSQL row-level security, `tenants:rollback` (Laravel Go migrations have no rollback) and `tenants:run`.
- Queued notifications that reload their notifiable model do it on the central database.
- Domains are stored lowercase and validated; a subdomain is one label under a central domain.

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
