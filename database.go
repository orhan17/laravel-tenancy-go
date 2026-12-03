package tenancy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/event"
)

// DatabaseName returns the name of the tenant's database or schema: the
// tenant's tenancy_db_name attribute, or its ID between Prefix and Suffix.
func DatabaseName(ctx context.Context, tenant *Tenant) (string, error) {
	return from(ctx).databaseName(tenant)
}

func (t *Tenancy) databaseName(tenant *Tenant) (string, error) {
	name, _ := tenant.Get("tenancy_db_name").(string)
	if name == "" {
		name = t.cfg.Prefix + tenant.ID + t.cfg.Suffix
	}
	// The name goes into file paths and SQL identifiers.
	if !namePattern.MatchString(name) {
		return "", fmt.Errorf("tenancy: %q can't name a database: use letters, digits, - and _", name)
	}

	return name, nil
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)

// target is where a tenant's database lives.
type target struct {
	cfg    db.Config
	scheme string
	name   string
	// file is the SQLite database's path.
	file string
}

func (t *Tenancy) target(tenant *Tenant) (target, error) {
	name, err := t.databaseName(tenant)
	if err != nil {
		return target{}, err
	}

	cfg := db.Config{
		Name:           "tenant:" + tenant.ID,
		BasePath:       t.root,
		MaxConnections: t.cfg.MaxConnections,
		IdleTimeout:    t.cfg.IdleTimeout,
	}
	if t.cfg.DatabaseFor != nil {
		custom, err := t.cfg.DatabaseFor(tenant)
		if err != nil {
			return target{}, err
		}

		return t.customTarget(custom, cfg, name)
	}

	template := t.cfg.TemplateURL
	scheme, rest, ok := strings.Cut(template, ":")
	if !ok {
		return target{}, errors.New("tenancy: tenant databases copy DATABASE_URL or TENANCY_TEMPLATE_URL, but neither is a database URL")
	}
	scheme = strings.ToLower(scheme)

	switch {
	case scheme == "sqlite":
		if t.cfg.Database == Schema {
			return target{}, errors.New("tenancy: schemas need PostgreSQL, but the template database is SQLite")
		}
		path, query, _ := strings.Cut(strings.TrimPrefix(rest, "//"), "?")
		if path == ":memory:" || path == "" {
			return target{}, errors.New("tenancy: tenant databases can't copy an in-memory SQLite database; set TENANCY_TEMPLATE_URL to a file, such as sqlite:storage/database.sqlite")
		}
		file := filepath.Join(filepath.Dir(path), name+".sqlite")
		cfg.URL = "sqlite:" + file
		if query != "" {
			cfg.URL += "?" + query
		}
		if !filepath.IsAbs(file) && t.root != "" {
			file = filepath.Join(t.root, file)
		}

		return target{cfg: cfg, scheme: scheme, name: name, file: file}, nil

	case scheme == "postgres" || scheme == "postgresql" || scheme == "mysql" || scheme == "mariadb":
		u, err := url.Parse(template)
		if err != nil {
			return target{}, fmt.Errorf("tenancy: the template database URL isn't valid: %w", errors.Unwrap(err))
		}
		if t.cfg.Database == Schema {
			if scheme != "postgres" && scheme != "postgresql" {
				return target{}, fmt.Errorf("tenancy: schemas need PostgreSQL, but the template database is %s", scheme)
			}
			cfg.URL = template
			cfg.Init = []string{"set search_path to " + quote(scheme, name)}
		} else {
			u.Path = "/" + name
			cfg.URL = u.String()
		}

		return target{cfg: cfg, scheme: scheme, name: name}, nil
	}

	return target{}, fmt.Errorf("tenancy: tenant databases can be SQLite, MySQL, MariaDB or PostgreSQL ones, not %s ones", scheme)
}

// customTarget is the target of a configuration that DatabaseFor returned.
// Its URL names the tenant's database, which Create creates and Delete
// drops, while a schema still comes from the tenant's ID, and every query
// runs in it.
func (t *Tenancy) customTarget(custom, defaults db.Config, name string) (target, error) {
	custom.Name = cmp.Or(custom.Name, defaults.Name)
	custom.BasePath = cmp.Or(custom.BasePath, defaults.BasePath)
	custom.IdleTimeout = cmp.Or(custom.IdleTimeout, defaults.IdleTimeout)
	scheme, rest, _ := strings.Cut(custom.URL, ":")
	scheme = strings.ToLower(scheme)

	switch {
	case t.cfg.Database == Schema:
		if scheme != "postgres" && scheme != "postgresql" {
			return target{}, fmt.Errorf("tenancy: schemas need PostgreSQL, but DatabaseFor returned a %s database", scheme)
		}
		custom.Init = append(slices.Clone(custom.Init), "set search_path to "+quote(scheme, name))

		return target{cfg: custom, scheme: scheme, name: name}, nil

	case scheme == "sqlite":
		path, _, _ := strings.Cut(strings.TrimPrefix(rest, "//"), "?")
		if path == ":memory:" || path == "" {
			return target{}, errors.New("tenancy: DatabaseFor returned an in-memory SQLite database, which every connection sees empty")
		}
		if !filepath.IsAbs(path) && custom.BasePath != "" {
			path = filepath.Join(custom.BasePath, path)
		}

		return target{cfg: custom, scheme: scheme, name: name, file: path}, nil
	}

	u, err := url.Parse(custom.URL)
	if err != nil {
		return target{}, fmt.Errorf("tenancy: DatabaseFor returned a URL that isn't valid: %w", errors.Unwrap(err))
	}
	if own := strings.TrimPrefix(u.Path, "/"); own != "" {
		if !namePattern.MatchString(own) {
			return target{}, fmt.Errorf("tenancy: %q can't name a database: use letters, digits, - and _", own)
		}
		name = own
	}

	return target{cfg: custom, scheme: scheme, name: name}, nil
}

// quote quotes a name that namePattern allowed as an SQL identifier.
func quote(scheme, name string) string {
	if scheme == "mysql" || scheme == "mariadb" {
		return "`" + name + "`"
	}

	return `"` + name + `"`
}

// pool is a tenant's open database, and the configuration it was opened
// with.
type pool struct {
	conn *db.DB
	key  string
}

// connection returns the tenant's database, opening it the first time, and
// again when its configuration changed, such as its tenancy_db_name.
func (t *Tenancy) connection(ctx context.Context, tenant *Tenant) (*db.DB, error) {
	target, err := t.target(tenant)
	if err != nil {
		return nil, err
	}
	key := target.cfg.URL + "\x00" + target.cfg.WriteURL + "\x00" + strings.Join(target.cfg.Init, "\x00")

	t.mu.Lock()
	defer t.mu.Unlock()

	old, ok := t.pools[tenant.ID]
	if ok && old.key == key {
		return old.conn, nil
	}
	if len(t.cfg.Drivers) == 0 {
		return nil, errors.New("tenancy: Config.Drivers lists no database drivers to open tenant databases with")
	}
	conn, err := db.Open(target.cfg, t.cfg.Drivers...)
	if err != nil {
		return nil, err
	}
	for _, p := range sqlPools(conn) {
		p.SetMaxIdleConns(t.cfg.MaxIdleConnections)
	}
	if central := currentOf(ctx); central != nil && central.central != nil {
		conn = conn.WithMorphs(central.central.Morphs()...)
	}
	if ok {
		// Queries that started on the old database finish first.
		_ = old.conn.Close()
	}
	t.pools[tenant.ID] = pool{conn: conn, key: key}

	return conn, nil
}

// sqlPools returns the database's pools: its reader's and, when it has
// one, its writer's.
func sqlPools(conn *db.DB) []*sql.DB {
	pools := []*sql.DB{conn.Pool()}
	if writer := conn.Writer().Pool(); writer != pools[0] {
		pools = append(pools, writer)
	}

	return pools
}

// release closes the unused connections of the tenant's pool, after work
// that goes through many tenants, such as tenants:migrate, so they don't
// hold the server's connections until they time out. Queries running on
// the pool aren't affected.
func (t *Tenancy) release(tenant *Tenant) {
	t.mu.Lock()
	p, ok := t.pools[tenant.ID]
	t.mu.Unlock()
	if !ok {
		return
	}
	for _, sqlPool := range sqlPools(p.conn) {
		sqlPool.SetMaxIdleConns(0)
		sqlPool.SetMaxIdleConns(t.cfg.MaxIdleConnections)
	}
}

// close closes the tenant database's pool, if it's open.
func (t *Tenancy) close(tenant *Tenant) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	p, ok := t.pools[tenant.ID]
	if !ok {
		return nil
	}
	delete(t.pools, tenant.ID)

	return p.conn.Close()
}

// ErrDatabaseExists is the error of creating a tenant database that exists.
var ErrDatabaseExists = errors.New("tenancy: the tenant's database already exists")

// CreateDatabase creates the tenant's database, or its schema.
func CreateDatabase(ctx context.Context, tenant *Tenant) error {
	ctx = Central(ctx)
	t := from(ctx)
	target, err := t.target(tenant)
	if err != nil {
		return err
	}

	switch {
	case target.file != "":
		if err := os.MkdirAll(filepath.Dir(target.file), 0o755); err != nil {
			return err
		}
		file, err := os.OpenFile(target.file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, fs.ErrExist) {
			return ErrDatabaseExists
		}
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}

	case t.cfg.Database == Schema:
		if err := createSchema(ctx, target, t.cfg.Drivers); err != nil {
			return err
		}

	default:
		if err := createDatabase(ctx, target, t.cfg.Drivers); err != nil {
			return err
		}
	}

	return dispatch(ctx, DatabaseCreated{Tenant: tenant})
}

// DeleteDatabase closes the tenant's connections and deletes its database,
// or its schema with everything in it. A database that doesn't exist is
// fine.
func DeleteDatabase(ctx context.Context, tenant *Tenant) error {
	ctx = Central(ctx)
	t := from(ctx)
	target, err := t.target(tenant)
	if err != nil {
		return err
	}
	if err := t.close(tenant); err != nil {
		return err
	}

	switch {
	case target.file != "":
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			if err := os.Remove(target.file + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}

	case t.cfg.Database == Schema:
		err := onServer(ctx, target, t.cfg.Drivers, true, func(ctx context.Context) error {
			_, err := db.Exec(ctx, "drop schema if exists "+quote(target.scheme, target.name)+" cascade")

			return err
		})
		if err != nil {
			return err
		}

	default:
		if err := dropDatabase(ctx, target, t.cfg.Drivers); err != nil {
			return err
		}
	}

	return dispatch(ctx, DatabaseDeleted{Tenant: tenant})
}

// createDatabase creates a MySQL, MariaDB or PostgreSQL database. Unlike
// db.CreateDatabase, it fails with ErrDatabaseExists when the database
// exists, so Create never takes over, and Delete never drops, a database
// that isn't the new tenant's.
func createDatabase(ctx context.Context, target target, drivers []db.Driver) error {
	return onServer(ctx, target, drivers, false, func(ctx context.Context) error {
		query := "select count(*) from pg_database where datname = ?"
		if target.scheme == "mysql" || target.scheme == "mariadb" {
			query = "select count(*) from information_schema.schemata where schema_name = ?"
		}
		exists, err := db.Select[int](ctx, query, target.name)
		if err != nil {
			return err
		}
		if exists[0] > 0 {
			return ErrDatabaseExists
		}

		_, err = db.Exec(ctx, "create database "+quote(target.scheme, target.name))

		return err
	})
}

// dropDatabase drops a MySQL, MariaDB or PostgreSQL database.
func dropDatabase(ctx context.Context, target target, drivers []db.Driver) error {
	return onServer(ctx, target, drivers, false, func(ctx context.Context) error {
		statement := "drop database if exists " + quote(target.scheme, target.name)
		if target.scheme != "mysql" && target.scheme != "mariadb" {
			// Other processes, such as queue workers, may keep idle
			// connections to it. PostgreSQL 13 and later close them.
			statement += " with (force)"
		}
		_, err := db.Exec(ctx, statement)

		return err
	})
}

// createSchema creates a PostgreSQL schema, or fails with
// ErrDatabaseExists when it exists.
func createSchema(ctx context.Context, target target, drivers []db.Driver) error {
	return onServer(ctx, target, drivers, true, func(ctx context.Context) error {
		exists, err := db.Select[int](ctx, "select count(*) from information_schema.schemata where schema_name = ?", target.name)
		if err != nil {
			return err
		}
		if exists[0] > 0 {
			return ErrDatabaseExists
		}

		_, err = db.Exec(ctx, "create schema "+quote(target.scheme, target.name))

		return err
	})
}

// onServer runs fn on a connection of its own to the target's server:
// through its administrative database, as db.CreateDatabase does, or
// through the target's own database when same is set. A connection of its
// own commits at once, outside any transaction ctx runs in, so the tenant's
// connections see what it did.
func onServer(ctx context.Context, target target, drivers []db.Driver, same bool, fn func(ctx context.Context) error) error {
	u, err := url.Parse(target.cfg.URL)
	if err != nil {
		return err
	}
	switch {
	case same:
	case target.scheme == "mysql" || target.scheme == "mariadb":
		u.Path = "/"
	default:
		u.Path = "/postgres"
	}

	cfg := target.cfg
	cfg.URL = u.String()
	cfg.MaxConnections = 1
	cfg.Init = nil
	server, err := db.Open(cfg, drivers...)
	if err != nil {
		return err
	}
	defer server.Close()

	return fn(server.Context(ctx))
}

// Migrate runs the tenant migrations that haven't run on the tenant's
// database.
func Migrate(ctx context.Context, tenant *Tenant) error {
	return migrate(ctx, tenant, false)
}

// MigrateFresh drops every table of the tenant's database and runs the
// tenant migrations again.
func MigrateFresh(ctx context.Context, tenant *Tenant) error {
	return migrate(ctx, tenant, true)
}

func migrate(ctx context.Context, tenant *Tenant, fresh bool) error {
	defer from(ctx).release(tenant)

	return Run(ctx, tenant, func(ctx context.Context) error {
		t := from(ctx)
		migrator := db.Migrator{DB: db.From(ctx), Migrations: t.cfg.Migrations}

		run := migrator.Migrate
		if fresh {
			run = migrator.Fresh
		}
		ran, err := run(ctx)
		if err != nil {
			return fmt.Errorf("tenancy: migrating tenant %s: %w", tenant.ID, err)
		}

		return dispatch(Central(ctx), DatabaseMigrated{Tenant: tenant, Ran: ran})
	})
}

// Seed runs the tenant seeders on the tenant's database, in one transaction.
func Seed(ctx context.Context, tenant *Tenant) error {
	defer from(ctx).release(tenant)

	return Run(ctx, tenant, func(ctx context.Context) error {
		t := from(ctx)
		err := db.Transaction(ctx, func(ctx context.Context) error {
			for _, seeder := range t.cfg.Seeders {
				seed := ctx
				if seeder.WithoutEvents {
					seed = event.Muted(ctx)
				}
				if err := seeder.Run(seed); err != nil {
					return fmt.Errorf("tenancy: seeding tenant %s with %s: %w", tenant.ID, seeder.Name, err)
				}
			}

			return nil
		})
		if err != nil {
			return err
		}

		return dispatch(Central(ctx), DatabaseSeeded{Tenant: tenant})
	})
}
