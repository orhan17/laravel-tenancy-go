package tenancy_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"

	"go.laravel.com/db"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// postgresURL returns the PostgreSQL server of the server tests, or skips.
func postgresURL(t *testing.T) string {
	t.Helper()

	raw := os.Getenv("TENANCY_TEST_POSTGRES_URL")
	if raw == "" {
		t.Skip("no PostgreSQL server URL set")
	}

	return raw
}

// dropAfter drops the databases or schemas now and after the test.
func dropAfter(t *testing.T, server *db.DB, raw, mode string, names ...string) {
	t.Helper()

	for _, name := range names {
		drop(t, server, raw, mode, name)
	}
	t.Cleanup(func() {
		for _, name := range names {
			drop(t, server, raw, mode, name)
		}
	})
}

// A DatabaseFor that only changes the pool still gives each tenant its own
// schema.
func TestDatabaseForKeepsSchemasApart(t *testing.T) {
	central := postgresURL(t)
	server := open(t, central)
	dropAfter(t, server, central, tenancy.Schema, "tenantacme", "tenantbeta")

	a := newAppWith(t, map[string]string{"DATABASE_URL": central, "TENANCY_DATABASE": tenancy.Schema}, func(cfg *tenancy.Config) {
		cfg.DatabaseFor = func(*tenancy.Tenant) (db.Config, error) {
			return db.Config{URL: central, MaxConnections: 3}, nil
		}
	})
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")

	addPost(t, a.as(t, acme), "acme secret")
	if got := titles(t, a.as(t, beta)); len(got) != 0 {
		t.Fatalf("beta sees %v", got)
	}
	if has, err := db.From(a.Context()).Schema().HasTable(a.Context(), "posts"); err != nil || has {
		t.Fatalf("the central schema has posts: %v, %v", has, err)
	}
}

// A DatabaseFor that names the database creates, migrates and deletes that
// database, not the one the prefix would name.
func TestDatabaseForNamesTheDatabase(t *testing.T) {
	for name, central := range map[string]string{
		"postgres": os.Getenv("TENANCY_TEST_POSTGRES_URL"),
		"mysql":    os.Getenv("TENANCY_TEST_MYSQL_URL"),
	} {
		t.Run(name, func(t *testing.T) {
			if central == "" {
				t.Skip("no server URL set")
			}
			server := open(t, central)
			dropAfter(t, server, central, tenancy.Separate, "customer_acme", "tenantacme")
			exists := existsOn(t, server, central, tenancy.Separate)

			a := newAppWith(t, map[string]string{"DATABASE_URL": central}, func(cfg *tenancy.Config) {
				cfg.DatabaseFor = func(tenant *tenancy.Tenant) (db.Config, error) {
					u, _ := url.Parse(central)
					u.Path = "/customer_" + tenant.ID

					return db.Config{URL: u.String(), MaxConnections: 2}, nil
				}
			})
			acme := a.create(t, "acme")
			if !exists("customer_acme") || exists("tenantacme") {
				t.Fatalf("customer_acme: %v, tenantacme: %v", exists("customer_acme"), exists("tenantacme"))
			}
			addPost(t, a.as(t, acme), "Acme's")

			if err := tenancy.Delete(a.Context(), acme); err != nil {
				t.Fatal(err)
			}
			if exists("customer_acme") {
				t.Fatal("Delete left customer_acme")
			}
		})
	}
}

// Tenants' pools give their idle connections back, so creating and
// migrating many tenants fits in a server's connections. The test server
// allows 40.
func TestManyTenantsFitTheServer(t *testing.T) {
	central := postgresURL(t)
	server := open(t, central)
	var names []string
	for i := range 30 {
		names = append(names, fmt.Sprintf("tenantmany%02d", i))
	}
	dropAfter(t, server, central, tenancy.Separate, names...)

	a := newAppWith(t, map[string]string{"DATABASE_URL": central}, func(cfg *tenancy.Config) {
		cfg.Seeders = append(cfg.Seeders, welcomeSeeder)
	})
	held := func(step string) {
		t.Helper()
		n, err := db.Select[int](server.Context(context.Background()), "select count(*) from pg_stat_activity where datname like 'tenantmany%'")
		if err != nil {
			t.Fatal(err)
		}
		if n[0] > 0 {
			t.Fatalf("after %s, the tenants' pools hold %d connections", step, n[0])
		}
	}

	for i := range 30 {
		a.create(t, fmt.Sprintf("many%02d", i))
	}
	held("Create")
	a.Command("tenants:migrate").AssertSuccessful()
	held("tenants:migrate")
	a.Command("tenants:seed").AssertSuccessful()
	held("tenants:seed")
	err := tenancy.RunForEach(a.Context(), nil, func(ctx context.Context, _ *tenancy.Tenant) error {
		_, err := db.Select[int](ctx, "select count(*) from posts")

		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	held("RunForEach")
}

// A tenant's pool keeps one unused connection after a busy moment.
func TestATenantsPoolKeepsFewIdleConnections(t *testing.T) {
	central := postgresURL(t)
	server := open(t, central)
	dropAfter(t, server, central, tenancy.Separate, "tenantacme")

	// Without migrations, nothing has used the pool before the test.
	a := newAppWith(t, map[string]string{"DATABASE_URL": central}, func(cfg *tenancy.Config) {
		cfg.MigrateOnCreate = false
	})
	acme := a.create(t, "acme")
	pool := db.From(a.as(t, acme)).Pool()

	var txs []*sql.Tx
	for range 3 {
		tx, err := pool.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		txs = append(txs, tx)
	}
	for _, tx := range txs {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if idle := pool.Stats().Idle; idle != 1 {
		t.Fatalf("the pool keeps %d idle connections", idle)
	}
}

// Delete drops a database that another process still has a connection to,
// such as a queue worker's idle one.
func TestDeleteWhileAnotherProcessIsConnected(t *testing.T) {
	central := postgresURL(t)
	server := open(t, central)
	dropAfter(t, server, central, tenancy.Separate, "tenantacme")
	exists := existsOn(t, server, central, tenancy.Separate)

	a := newAppWith(t, map[string]string{"DATABASE_URL": central})
	acme := a.create(t, "acme")

	u, _ := url.Parse(central)
	u.Path = "/tenantacme"
	other := open(t, u.String())
	if err := other.Pool().PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if exists("tenantacme") {
		t.Fatal("Delete left acme's database")
	}
}
