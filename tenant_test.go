package tenancy_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.laravel.com/db"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

func TestCreateGivesATenantWithoutAnIDAUUID(t *testing.T) {
	a := newApp(t)
	tenant := a.create(t, "")

	if len(tenant.ID) != 36 {
		t.Fatalf("ID = %q, want a UUID", tenant.ID)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "tenant"+tenant.ID+".sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestFindAndFindByDomain(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme.com", "acme")

	if tenant, err := tenancy.Find(a.Context(), "acme"); err != nil || tenant.ID != "acme" {
		t.Fatalf("Find = %v, %v", tenant, err)
	}
	if tenant, err := tenancy.FindByDomain(a.Context(), "ACME.com"); err != nil || tenant.ID != "acme" {
		t.Fatalf("FindByDomain = %v, %v", tenant, err)
	}

	_, err := tenancy.Find(a.Context(), "nobody")
	var notFound *tenancy.NotFoundError
	if !errors.As(err, &notFound) || notFound.By != "id" || notFound.Value != "nobody" {
		t.Fatalf("Find = %v, want a NotFoundError", err)
	}
	if notFound.StatusCode() != http.StatusNotFound || notFound.Error() != `tenancy: no tenant has the id "nobody"` {
		t.Fatalf("NotFoundError = %d %q", notFound.StatusCode(), notFound.Error())
	}
	if _, err := tenancy.FindByDomain(a.Context(), "nobody.com"); !errors.As(err, &notFound) || notFound.By != "domain" {
		t.Fatalf("FindByDomain = %v, want a NotFoundError", err)
	}
	if msg := (&tenancy.NotFoundError{By: "path"}).Error(); msg != "tenancy: the request identifies no tenant by path" {
		t.Fatalf("Error = %q", msg)
	}
}

func TestFindLooksInTheCentralDatabaseFromATenantsContext(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	a.create(t, "beta", "beta.com")
	ctx := a.as(t, acme)

	if tenant, err := tenancy.FindByDomain(ctx, "beta.com"); err != nil || tenant.ID != "beta" {
		t.Fatalf("FindByDomain = %v, %v", tenant, err)
	}
	all, err := tenancy.All(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("All = %v, %v", all, err)
	}
}

func TestDomains(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")
	beta := a.create(t, "beta")

	if err := tenancy.AddDomain(a.Context(), acme, " Shop.Acme.com "); err != nil {
		t.Fatal(err)
	}
	if got := domains(t, a.Context(), acme); !slices.Equal(got, []string{"acme.com", "shop.acme.com"}) {
		t.Fatalf("domains = %v", got)
	}

	err := tenancy.AddDomain(a.Context(), beta, "acme.com")
	var taken *tenancy.DomainTakenError
	if !errors.As(err, &taken) || taken.Domain != "acme.com" || taken.StatusCode() != http.StatusUnprocessableEntity {
		t.Fatalf("AddDomain = %v, want a DomainTakenError", err)
	}
	if err.Error() != `tenancy: the domain "acme.com" belongs to another tenant` {
		t.Fatalf("Error = %q", err.Error())
	}

	for _, invalid := range []string{"", "acme..com", "-acme.com", "acme-.com", "ac me.com", "acme.com/x", "acme.com:80"} {
		if err := tenancy.AddDomain(a.Context(), beta, invalid); err == nil {
			t.Errorf("AddDomain(%q) succeeded", invalid)
		}
	}

	if err := tenancy.RemoveDomain(a.Context(), "ACME.com"); err != nil {
		t.Fatal(err)
	}
	if got := domains(t, a.Context(), acme); !slices.Equal(got, []string{"shop.acme.com"}) {
		t.Fatalf("domains = %v", got)
	}
	if err := tenancy.AddDomain(a.Context(), beta, "acme.com"); err != nil {
		t.Fatalf("a removed domain is still taken: %v", err)
	}
}

func TestCreateWithATakenDomainCreatesNothing(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme.com")

	err := tenancy.Create(a.Context(), &tenancy.Tenant{ID: "beta"}, "beta.com", "acme.com")
	if _, ok := errors.AsType[*tenancy.DomainTakenError](err); !ok {
		t.Fatalf("Create = %v, want a DomainTakenError", err)
	}

	a.AssertDatabaseMissing("tenants", db.Values{"id": "beta"})
	a.AssertDatabaseMissing("domains", db.Values{"domain": "beta.com"})
	if _, err := os.Stat(filepath.Join(a.dir, "tenantbeta.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the database file exists: %v", err)
	}
}

func TestCreateUndoesWhatAFailedMigrationLeft(t *testing.T) {
	broken := errors.New("broken migration")
	a := newApp(t, func(cfg *tenancy.Config) {
		cfg.Migrations = append(cfg.Migrations, db.Migration{Name: "2026_01_02_000000_break", Run: func(context.Context) error { return broken }})
	})

	err := tenancy.Create(a.Context(), &tenancy.Tenant{ID: "acme"}, "acme.com")
	if !errors.Is(err, broken) {
		t.Fatalf("Create = %v, want the migration's error", err)
	}

	a.AssertDatabaseMissing("tenants", db.Values{"id": "acme"})
	a.AssertDatabaseMissing("domains", db.Values{"domain": "acme.com"})
	if _, err := os.Stat(filepath.Join(a.dir, "tenantacme.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the database file exists: %v", err)
	}
}

func TestCreateFailsWhenTheDatabaseExists(t *testing.T) {
	a := newApp(t)
	if err := os.WriteFile(filepath.Join(a.dir, "tenantacme.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	err := tenancy.Create(a.Context(), &tenancy.Tenant{ID: "acme"})
	if !errors.Is(err, tenancy.ErrDatabaseExists) {
		t.Fatalf("Create = %v, want ErrDatabaseExists", err)
	}
	a.AssertDatabaseMissing("tenants", db.Values{"id": "acme"})
	if _, err := os.Stat(filepath.Join(a.dir, "tenantacme.sqlite")); err != nil {
		t.Fatalf("a failed Create removed a database it didn't create: %v", err)
	}
}

func TestDeleteRemovesTheDatabaseTheDomainsAndTheRow(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")
	a.create(t, "beta", "beta.com")
	addPost(t, a.as(t, acme), "Hello")

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}

	a.AssertDatabaseMissing("tenants", db.Values{"id": "acme"})
	a.AssertDatabaseMissing("domains", db.Values{"tenant_id": "acme"})
	a.AssertDatabaseHas("domains", db.Values{"domain": "beta.com"})
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Stat(filepath.Join(a.dir, "tenantacme.sqlite"+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("tenantacme.sqlite%s exists: %v", suffix, err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.dir, "tenantbeta.sqlite")); err != nil {
		t.Fatalf("beta's database is gone: %v", err)
	}
	a.Get("http://acme.com/api/domain/posts").AssertNotFound()

	// The tenant can come back with a fresh database.
	again := a.create(t, "acme", "acme.com")
	if got := titles(t, a.as(t, again)); len(got) != 0 {
		t.Fatalf("the new database has %v", got)
	}
}

func TestDataAttributesAndTheDatabaseName(t *testing.T) {
	a := newApp(t)
	tenant := &tenancy.Tenant{ID: "acme"}
	if tenant.Get("plan") != nil {
		t.Fatal("Get on empty data isn't nil")
	}
	tenant.Set("plan", "pro")
	tenant.Set("tenancy_db_name", "acme_db")
	if err := tenancy.Create(a.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "acme_db.sqlite")); err != nil {
		t.Fatalf("tenancy_db_name was ignored: %v", err)
	}

	found, err := tenancy.Find(a.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if found.Get("plan") != "pro" {
		t.Fatalf("plan = %v", found.Get("plan"))
	}

	found.Set("plan", "free")
	if err := tenancy.Save(a.Context(), found); err != nil {
		t.Fatal(err)
	}
	if again, _ := tenancy.Find(a.Context(), "acme"); again.Get("plan") != "free" {
		t.Fatalf("plan = %v after Save", again.Get("plan"))
	}

	if name, err := tenancy.DatabaseName(a.Context(), found); err != nil || name != "acme_db" {
		t.Fatalf("DatabaseName = %q, %v", name, err)
	}
	var empty tenancy.Tenant
	empty.Data = &db.JSON[map[string]any]{}
	empty.Set("x", 1)
	if empty.Get("x") != 1 {
		t.Fatal("Set on nil data map lost the value")
	}
}

func TestPrefixAndSuffixNameTheDatabase(t *testing.T) {
	a := newAppWith(t, map[string]string{"TENANCY_DB_PREFIX": "t_", "TENANCY_DB_SUFFIX": "_db"})
	acme := a.create(t, "acme")

	if name, _ := tenancy.DatabaseName(a.Context(), acme); name != "t_acme_db" {
		t.Fatalf("DatabaseName = %q", name)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "t_acme_db.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestUnsafeDatabaseNamesFail(t *testing.T) {
	a := newApp(t)

	for _, id := range []string{"../evil", "a b", "x;drop", "acme\"", "a/b"} {
		err := tenancy.Create(a.Context(), &tenancy.Tenant{ID: id})
		if err == nil {
			t.Errorf("Create(%q) succeeded", id)
		}
		a.AssertDatabaseMissing("tenants", db.Values{"id": id})
	}

	tenant := &tenancy.Tenant{ID: "acme"}
	tenant.Set("tenancy_db_name", "../../etc")
	if _, err := tenancy.DatabaseName(a.Context(), tenant); err == nil {
		t.Fatal("DatabaseName accepted ../../etc")
	}
}

func TestSeedOnCreateRunsTheTenantSeeders(t *testing.T) {
	a := newApp(t, func(cfg *tenancy.Config) {
		cfg.SeedOnCreate = true
		cfg.Seeders = append(cfg.Seeders, welcomeSeeder)
	})
	acme := a.create(t, "acme")

	if got := titles(t, a.as(t, acme)); !slices.Equal(got, []string{"Welcome, acme"}) {
		t.Fatalf("titles = %v", got)
	}
}

func TestResolverCacheIsForgottenWhenDomainsChange(t *testing.T) {
	a := newAppWith(t, map[string]string{"TENANCY_RESOLVER_CACHE_TTL": "3600"})
	acme := a.create(t, "acme", "acme.com")

	a.Get("http://acme.com/api/domain/posts").AssertOK()
	a.Get("http://acme.com/api/domain/posts").AssertOK()

	if err := tenancy.RemoveDomain(a.Context(), "acme.com"); err != nil {
		t.Fatal(err)
	}
	a.Get("http://acme.com/api/domain/posts").AssertNotFound()

	if err := tenancy.AddDomain(a.Context(), acme, "acme.com"); err != nil {
		t.Fatal(err)
	}
	a.Get("http://acme.com/api/domain/posts").AssertOK()

	acme.Set("plan", "pro")
	if err := tenancy.Save(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if found, _ := tenancy.FindByDomain(a.Context(), "acme.com"); found.Get("plan") != "pro" {
		t.Fatalf("the cache kept the old tenant: %v", found.Get("plan"))
	}
	if found, _ := tenancy.Find(a.Context(), "acme"); found.Get("plan") != "pro" {
		t.Fatalf("the cache kept the old tenant: %v", found.Get("plan"))
	}

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	a.Get("http://acme.com/api/domain/posts").AssertNotFound()
	if _, err := tenancy.Find(a.Context(), "acme"); err == nil {
		t.Fatal("Find found a deleted tenant in the cache")
	}
}

func domains(t testing.TB, ctx context.Context, tenant *tenancy.Tenant) []string {
	t.Helper()

	rows, err := tenancy.Domains(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Domain
	}

	return names
}

func TestFindUsesTheResolverCache(t *testing.T) {
	a := newAppWith(t, map[string]string{"TENANCY_RESOLVER_CACHE_TTL": "3600"})
	a.create(t, "acme", "acme.com")

	if _, err := tenancy.Find(a.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.FindByDomain(a.Context(), "acme.com"); err != nil {
		t.Fatal(err)
	}
	// Rows deleted behind the package's back stay cached until the TTL.
	if _, err := db.Exec(a.Context(), "delete from domains"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(a.Context(), "delete from tenants"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.Find(a.Context(), "acme"); err != nil {
		t.Fatalf("Find skipped the cache: %v", err)
	}
	if _, err := tenancy.FindByDomain(a.Context(), "acme.com"); err != nil {
		t.Fatalf("FindByDomain skipped the cache: %v", err)
	}
}

func TestAddDomainForgetsAStaleCachedDomain(t *testing.T) {
	a := newAppWith(t, map[string]string{"TENANCY_RESOLVER_CACHE_TTL": "3600"})
	a.create(t, "acme", "shop.com")
	if _, err := tenancy.FindByDomain(a.Context(), "shop.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(a.Context(), "delete from domains"); err != nil {
		t.Fatal(err)
	}

	a.create(t, "beta", "shop.com")

	if tenant, err := tenancy.FindByDomain(a.Context(), "shop.com"); err != nil || tenant.ID != "beta" {
		t.Fatalf("FindByDomain = %v, %v; want beta", tenant, err)
	}
}
