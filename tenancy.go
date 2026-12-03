// Package tenancy makes a Laravel Go application multi-tenant. It is a port
// of stancl/tenancy: it identifies the tenant of each request by its domain,
// subdomain, path or request data, and runs the request with the tenant's
// own database, cache and files. It creates, migrates, seeds and deletes
// tenant databases, and its commands migrate and seed every tenant.
//
// The tenant lives in the context, not in global state: Initialize returns
// a context whose queries, models and transactions run on the tenant's
// database, so one process serves many tenants at once.
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.laravel.com"
	"go.laravel.com/db"

	"github.com/orhan17/laravel-tenancy-go/migrations"
)

// Database modes.
const (
	// Separate gives each tenant a database of its own: a SQLite file, or a
	// database on the central database's MySQL, MariaDB or PostgreSQL server.
	Separate = "separate"
	// Schema gives each tenant a schema of its own in the central
	// PostgreSQL database.
	Schema = "schema"
	// Shared keeps every tenant in the central database, in rows with a
	// tenant_id column: single-database tenancy.
	Shared = "shared"
)

// Config is the package's configuration. Register fills it from the
// environment, then applies the functions passed to [New].
type Config struct {
	// CentralDomains are the hosts of the central application, such as
	// example.com. Subdomain identification takes a tenant's subdomain of
	// them, and PreventCentralAccess keeps tenants' routes off them.
	// TENANCY_CENTRAL_DOMAINS sets them, separated by commas, and they
	// default to APP_URL's host.
	CentralDomains []string

	// Database is the tenants' database mode: Separate, Schema or Shared.
	// TENANCY_DATABASE sets it.
	Database string
	// Prefix and Suffix surround a tenant's ID in its database or schema
	// name: tenant42 by default. TENANCY_DB_PREFIX and TENANCY_DB_SUFFIX set
	// them. A tenant whose data holds tenancy_db_name uses that name.
	Prefix, Suffix string
	// TemplateURL is the database URL that tenant databases copy, with
	// their own database name: the central DATABASE_URL by default.
	// TENANCY_TEMPLATE_URL sets it.
	TemplateURL string
	// DatabaseFor, when set, returns the database configuration of a
	// tenant, in place of the one built from TemplateURL.
	DatabaseFor func(tenant *Tenant) (db.Config, error)
	// Drivers are the database drivers that open tenant databases, such
	// as postgres.Driver: the ones the application lists in its Drivers.
	Drivers []db.Driver
	// MaxConnections limits each tenant database's connection pool. It
	// defaults to 5.
	MaxConnections int
	// MaxIdleConnections is how many unused connections each tenant's pool
	// keeps open, and IdleTimeout how long it keeps them. Every tenant a
	// process served has a pool, so they default to 1 and a minute, which
	// keeps many tenants within the database server's connections.
	MaxIdleConnections int
	IdleTimeout        time.Duration

	// Migrations are the tenant databases' migrations, which
	// tenants:migrate and new tenants run. The application's own
	// migrations run on the central database.
	Migrations []db.Migration
	// Seeders are the tenant databases' seeders, which tenants:seed runs,
	// and new tenants too when SeedOnCreate is set.
	Seeders []laravel.Seeder
	// CreateDatabase, MigrateOnCreate and SeedOnCreate are what Create does
	// for a new tenant's database. The first two default to true.
	CreateDatabase, MigrateOnCreate, SeedOnCreate bool

	// Bootstrappers make the rest of the application tenant-aware when
	// tenancy initializes, in order. They default to DatabaseBootstrapper
	// (unless Database is Shared) and ContextBootstrapper.
	Bootstrappers []Bootstrapper

	// CacheStore is the store that the tenant cache store keeps values in,
	// under each tenant's prefix: CACHE_STORE's by default.
	// TENANCY_CACHE_STORE sets it.
	CacheStore string
	// StorageRoot is the directory, relative to the root, that holds each
	// tenant's files in a directory of its own: storage/app/tenants by
	// default. TENANCY_STORAGE_ROOT sets it.
	StorageRoot string

	// CacheResolvers keeps which tenant a domain or ID belongs to in the
	// cache for this long, so identification doesn't query the central
	// database on each request. Zero, the default, turns it off.
	// TENANCY_RESOLVER_CACHE_TTL sets it in seconds.
	CacheResolvers time.Duration

	// ReservedSubdomains are subdomains of the central domains that no
	// tenant may take, such as admin for the central application's own
	// pages: www by default. TENANCY_RESERVED_SUBDOMAINS sets them,
	// separated by commas.
	ReservedSubdomains []string
}

// Tenancy is the package. Install it with laravel.Options.Packages.
type Tenancy struct {
	configure []func(cfg *Config)
	cfg       Config
	root      string

	mu    sync.Mutex
	pools map[string]pool
}

// New returns the package. Each configure function changes the settings that
// Register read from the environment.
func New(configure ...func(cfg *Config)) *Tenancy {
	return &Tenancy{configure: configure}
}

// Register reads the configuration and registers the central migrations, the
// tenant cache store and the tenants:* commands.
func (t *Tenancy) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		CentralDomains:     split(env.String("TENANCY_CENTRAL_DOMAINS", host(env.String("APP_URL", "")))),
		Database:           strings.ToLower(env.String("TENANCY_DATABASE", Separate)),
		Prefix:             env.String("TENANCY_DB_PREFIX", "tenant"),
		Suffix:             env.String("TENANCY_DB_SUFFIX", ""),
		TemplateURL:        env.String("TENANCY_TEMPLATE_URL", env.String("DATABASE_URL", "")),
		MaxConnections:     5,
		MaxIdleConnections: 1,
		IdleTimeout:        time.Minute,
		CreateDatabase:     true,
		MigrateOnCreate:    true,
		CacheStore:         strings.ToLower(env.String("TENANCY_CACHE_STORE", env.String("CACHE_STORE", "memory"))),
		StorageRoot:        env.String("TENANCY_STORAGE_ROOT", "storage/app/tenants"),
		CacheResolvers:     time.Duration(env.Int("TENANCY_RESOLVER_CACHE_TTL", 0)) * time.Second,
		ReservedSubdomains: split(env.String("TENANCY_RESERVED_SUBDOMAINS", "www")),
	}
	for _, configure := range t.configure {
		configure(&cfg)
	}

	switch cfg.Database {
	case Separate, Schema, Shared:
	default:
		return fmt.Errorf("tenancy: TENANCY_DATABASE is %q, but it must be %s, %s or %s", cfg.Database, Separate, Schema, Shared)
	}
	if cfg.Bootstrappers == nil {
		if cfg.Database != Shared {
			cfg.Bootstrappers = append(cfg.Bootstrappers, DatabaseBootstrapper{})
		}
		cfg.Bootstrappers = append(cfg.Bootstrappers, ContextBootstrapper{})
	}
	if slices.Contains(cfg.Bootstrappers, nil) {
		return errors.New("tenancy: Bootstrappers holds a nil bootstrapper")
	}
	if cfg.CacheStore == TenantStore {
		return errors.New("tenancy: the tenant cache store needs another store to keep values in: set TENANCY_CACHE_STORE")
	}
	if cfg.MaxIdleConnections < 0 {
		cfg.MaxIdleConnections = 0
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = time.Minute
	}
	if cfg.MaxConnections <= 0 {
		cfg.MaxConnections = 5
	}

	t.cfg = cfg
	t.root = app.Config().App.BasePath
	t.pools = map[string]pool{}

	app.Migrations(migrations.All...)
	app.CacheStore(TenantStore, tenantStore{base: cfg.CacheStore})
	app.Commands(&listCommand{}, &migrateCommand{}, &migrateCommand{fresh: true}, &seedCommand{})
	app.Services(t)

	return nil
}

// Config returns the configuration the package registered with.
func (t *Tenancy) Config() Config {
	return t.cfg
}

func from(ctx context.Context) *Tenancy {
	return laravel.ServicesOf[*Tenancy](ctx)
}

// split returns the comma-separated values of s, trimmed and lowercased.
func split(s string) []string {
	var values []string
	for value := range strings.SplitSeq(s, ",") {
		if value = strings.ToLower(strings.TrimSpace(value)); value != "" {
			values = append(values, value)
		}
	}

	return values
}

// host returns the host of a URL such as https://example.com:8000/app.
func host(url string) string {
	_, rest, ok := strings.Cut(url, "://")
	if !ok {
		rest = url
	}
	rest, _, _ = strings.Cut(rest, "/")
	rest, _, _ = strings.Cut(rest, ":")

	return rest
}

var _ laravel.Package = (*Tenancy)(nil)
