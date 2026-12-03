package tenancy_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"testing"

	"go.laravel.com/db"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// These tests run on real database servers when their URLs are set:
//
//	TENANCY_TEST_POSTGRES_URL=postgres://postgres:secret@localhost:5432/postgres?sslmode=disable
//	TENANCY_TEST_MYSQL_URL=mysql://root:secret@localhost:3306/app
//
// The URL's database is the central one, and the tests create and drop
// databases and schemas next to it.

func TestSeparateDatabasesOnPostgres(t *testing.T) {
	testServer(t, os.Getenv("TENANCY_TEST_POSTGRES_URL"), tenancy.Separate)
}

func TestSchemasOnPostgres(t *testing.T) {
	testServer(t, os.Getenv("TENANCY_TEST_POSTGRES_URL"), tenancy.Schema)
}

func TestSeparateDatabasesOnMySQL(t *testing.T) {
	testServer(t, os.Getenv("TENANCY_TEST_MYSQL_URL"), tenancy.Separate)
}

func testServer(t *testing.T, central, mode string) {
	if central == "" {
		t.Skip("no database server URL set")
	}

	server := open(t, central)
	exists := existsOn(t, server, central, mode)
	for _, name := range []string{"tenantacme", "tenantbeta", "keepme"} {
		drop(t, server, central, mode, name)
	}
	t.Cleanup(func() {
		for _, name := range []string{"tenantacme", "tenantbeta", "keepme"} {
			drop(t, server, central, mode, name)
		}
	})

	a := newAppWith(t, map[string]string{"DATABASE_URL": central, "TENANCY_DATABASE": mode})
	acme := a.create(t, "acme", "acme.com")
	beta := a.create(t, "beta", "beta.com")
	if !exists("tenantacme") || !exists("tenantbeta") {
		t.Fatal("the tenants' databases don't exist")
	}

	a.Post("http://acme.com/api/domain/posts", url.Values{"title": {"Acme's"}}).AssertOK()
	a.Post("http://beta.com/api/domain/posts", url.Values{"title": {"Beta's"}}).AssertOK()
	a.Get("http://acme.com/api/domain/posts").AssertOK().AssertSee("acme: Acme's").AssertDontSee("Beta's")
	a.Get("http://beta.com/api/domain/posts").AssertOK().AssertSee("beta: Beta's").AssertDontSee("Acme's")
	if has, err := db.From(a.Context()).Schema().HasTable(a.Context(), "posts"); err != nil || has {
		t.Fatalf("the central database has posts: %v, %v", has, err)
	}

	a.Command("tenants:migrate-fresh --tenants=acme").AssertSuccessful()
	if got := titles(t, a.as(t, acme)); len(got) != 0 {
		t.Fatalf("acme kept %v", got)
	}
	if got := titles(t, a.as(t, beta)); !slices.Equal(got, []string{"Beta's"}) {
		t.Fatalf("beta's titles = %v", got)
	}

	// A tenant never takes over a database that exists, so a failed Create
	// can't drop it.
	create(t, server, central, mode, "keepme")
	taker := &tenancy.Tenant{ID: "taker"}
	taker.Set("tenancy_db_name", "keepme")
	if err := tenancy.Create(a.Context(), taker); !errors.Is(err, tenancy.ErrDatabaseExists) {
		t.Fatalf("Create = %v, want ErrDatabaseExists", err)
	}
	if !exists("keepme") {
		t.Fatal("a failed Create dropped a database it didn't create")
	}

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if exists("tenantacme") {
		t.Fatal("Delete left acme's database")
	}
	if !exists("tenantbeta") {
		t.Fatal("Delete dropped beta's database")
	}
	a.Get("http://beta.com/api/domain/posts").AssertOK().AssertSee("Beta's")
}

// open connects to the server of url through its administrative database.
func open(t *testing.T, raw string) *db.DB {
	t.Helper()

	conn, err := db.Open(db.Config{URL: raw, MaxConnections: 2}, drivers...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	return conn
}

func isMySQL(raw string) bool {
	u, _ := url.Parse(raw)

	return u.Scheme == "mysql" || u.Scheme == "mariadb"
}

func existsOn(t *testing.T, server *db.DB, raw, mode string) func(name string) bool {
	return func(name string) bool {
		t.Helper()

		query := "select count(*) from pg_database where datname = ?"
		if mode == tenancy.Schema || isMySQL(raw) {
			query = "select count(*) from information_schema.schemata where schema_name = ?"
		}
		n, err := db.Select[int](server.Context(context.Background()), query, name)
		if err != nil {
			t.Fatal(err)
		}

		return n[0] > 0
	}
}

func quoted(raw, name string) string {
	if isMySQL(raw) {
		return "`" + name + "`"
	}

	return `"` + name + `"`
}

func create(t *testing.T, server *db.DB, raw, mode, name string) {
	t.Helper()

	kind := "database "
	if mode == tenancy.Schema {
		kind = "schema "
	}
	if _, err := server.Exec(context.Background(), "create "+kind+quoted(raw, name)); err != nil {
		t.Fatal(err)
	}
}

func drop(t *testing.T, server *db.DB, raw, mode, name string) {
	t.Helper()

	statement := "drop database if exists " + quoted(raw, name)
	if mode == tenancy.Schema {
		statement = "drop schema if exists " + quoted(raw, name) + " cascade"
	} else if !isMySQL(raw) {
		statement += " with (force)"
	}
	if _, err := server.Exec(context.Background(), statement); err != nil {
		t.Fatal(err)
	}
}
