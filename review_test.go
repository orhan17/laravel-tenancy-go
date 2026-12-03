package tenancy_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// Path and request data identification run on the central domain, so a
// universal route serves the tenant a request names and the central
// application otherwise.
func TestUniversalPathAndRequestDataRoutes(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme")

	a.Get("http://example.com/api/data-universal").AssertOK().AssertSee("central|")
	a.WithHeader("X-Tenant", "acme").Get("http://example.com/api/data-universal").AssertOK().AssertSee("acme|")
	a.WithHeader("X-Tenant", "nobody").Get("http://example.com/api/data-universal").AssertNotFound()

	a.Get("http://example.com/api/path-universal").AssertOK().AssertSee("central|")
	a.Get("http://example.com/api/path-universal/acme").AssertOK().AssertSee("acme|")

	// Domain identification still lets the central domains through.
	a.Get("http://example.com/api/universal").AssertOK().AssertSee("central|")
}

// A session that one tenant's request started can't be used for another
// tenant, whose user IDs name other users.
func TestScopedSessionsStayWithTheirTenant(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme")
	a.create(t, "beta")

	a.Get("http://example.com/scoped").AssertOK().AssertSee("central|")
	a.Get("http://example.com/scoped/acme").AssertOK().AssertSee("acme|")
	a.Get("http://example.com/scoped/acme").AssertOK()
	a.Get("http://example.com/scoped/beta").AssertStatus(http.StatusForbidden)
	a.Get("http://example.com/scoped").AssertOK().AssertSee("central|")
}

// In single-database tenancy, a tenant's context can't write another
// tenant's rows, and FromRoute doesn't find them.
func TestSharedRowsOfOtherTenants(t *testing.T) {
	a := sharedApp(t)
	acme := a.create(t, "acme")
	a.create(t, "beta")
	acmeCtx := a.as(t, acme)

	var other *tenancy.OtherTenantError
	if err := model.Create(acmeCtx, &Note{TenantID: "beta", Body: "planted"}); !errors.As(err, &other) || other.Tenant != "acme" || other.Row != "beta" {
		t.Fatalf("Create = %v", err)
	}
	if err := model.Create(acmeCtx, &Note{TenantID: "acme", Body: "acme's"}); err != nil {
		t.Fatal(err)
	}
	// The central context writes for any tenant.
	beta := &Note{TenantID: "beta", Body: "beta's"}
	if err := model.Create(a.Context(), beta); err != nil {
		t.Fatal(err)
	}

	if err := tenancy.Guard(acmeCtx, "beta"); !errors.As(err, &other) || !strings.Contains(err.Error(), "tenant acme can't write a row of tenant beta") {
		t.Fatalf("Guard = %v", err)
	}
	if err := tenancy.Guard(acmeCtx, "acme"); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.Guard(a.Context(), "beta"); err != nil {
		t.Fatal(err)
	}

	a.WithHeader("X-Tenant", "acme").Get("http://example.com/api/notes/1").AssertOK().AssertSee("acme's")
	a.WithHeader("X-Tenant", "acme").Get("http://example.com/api/notes/2").AssertNotFound()
	a.WithHeader("X-Tenant", "beta").Get("http://example.com/api/notes/2").AssertOK().AssertSee("beta's")
}

// In production, the tenant commands ask before they change the tenants'
// databases, unless they're given --force.
func TestTenantCommandsAskInProduction(t *testing.T) {
	a := newAppWith(t, map[string]string{"APP_ENV": "production", "APP_URL": "http://example.com"}, func(cfg *tenancy.Config) {
		cfg.Seeders = append(cfg.Seeders, welcomeSeeder)
	})
	acme := a.create(t, "acme")
	addPost(t, a.as(t, acme), "keep me")
	const question = "Are you sure you want to run this command on the tenants' databases?"

	a.Command("tenants:migrate-fresh", laraveltest.Answer(question, "no")).AssertSuccessful().AssertErrorOutputContains("production")
	if got := titles(t, a.as(t, acme)); len(got) != 1 {
		t.Fatalf("a declined migrate-fresh left %v", got)
	}
	a.Command("tenants:seed", laraveltest.Answer(question, "yes")).AssertSuccessful()
	if got := titles(t, a.as(t, acme)); len(got) != 2 {
		t.Fatalf("seeding left %v", got)
	}
	a.Command("tenants:migrate --force").AssertSuccessful().AssertErrorOutputMissing("production")
	a.Command("tenants:migrate-fresh --force").AssertSuccessful()
	if got := titles(t, a.as(t, acme)); len(got) != 0 {
		t.Fatalf("migrate-fresh --force left %v", got)
	}
}

// Tenant IDs name directories and cache keys, so they're checked in every
// mode, and two can't differ only in case.
func TestTenantIDs(t *testing.T) {
	for _, mode := range []string{tenancy.Separate, tenancy.Shared} {
		a := newAppWith(t, map[string]string{"TENANCY_DATABASE": mode})
		a.create(t, "acme")

		for _, id := range []string{"a:b", "../x", "Acme"} {
			if err := tenancy.Create(a.Context(), &tenancy.Tenant{ID: id}); err == nil {
				t.Errorf("%s: Create(%q) succeeded", mode, id)
			}
			if _, err := tenancy.Find(a.Context(), id); err == nil {
				t.Errorf("%s: Create(%q) stored the tenant", mode, id)
			}
		}
	}
}

// A tenant's files live by its ID, even when its database has a name of its
// own.
func TestStorageFollowsTheID(t *testing.T) {
	a := newApp(t)
	acme := &tenancy.Tenant{ID: "acme"}
	acme.Set("tenancy_db_name", "shared_name")
	if err := tenancy.Create(a.Context(), acme); err != nil {
		t.Fatal(err)
	}

	disk, err := tenancy.Storage(a.as(t, acme))
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(a.Context(), "a.txt", []byte("acme")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "tenants", "tenantacme", "a.txt")); err != nil {
		t.Fatal(err)
	}
}

// Keys of tenants whose IDs run into each other's keys stay apart. Laravel
// Go puts CACHE_PREFIX in front of a key before the store adds the
// tenant's, so tenant "a" and tenant "a_<prefix>" are the case to check.
func TestCacheKeysOfSimilarTenantsStayApart(t *testing.T) {
	a := newApp(t)
	prefix := config.From(a.Context()).Cache.Prefix
	short := a.create(t, "a")
	long := a.create(t, "a_"+strings.TrimSuffix(prefix, "_"))

	if err := cache.Put(a.as(t, short), prefix+"x", "short's", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, found, err := cache.Get[string](a.as(t, long), "x"); err != nil || found {
		t.Fatalf("%s reads %q, %v, %v", long.ID, got, found, err)
	}
}

// A tenant can't take a central domain or a reserved subdomain.
func TestCentralDomainsCantBeTaken(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")

	for _, domain := range []string{"example.com", "www", "www.example.com"} {
		var taken *tenancy.DomainTakenError
		if err := tenancy.AddDomain(a.Context(), acme, domain); !errors.As(err, &taken) {
			t.Errorf("AddDomain(%q) = %v", domain, err)
		}
	}
	if err := tenancy.AddDomain(a.Context(), acme, "admin"); err != nil {
		t.Errorf("admin isn't reserved by default: %v", err)
	}
	if err := tenancy.AddDomain(a.Context(), acme, "shop.example.com"); err != nil {
		t.Error(err)
	}
}
