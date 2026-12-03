package tenancy_test

import (
	"slices"
	"testing"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

func TestTenantsListShowsTheTenantsAndTheirDomains(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme.com", "acme")
	a.create(t, "beta")

	a.Command("tenants:list").AssertSuccessful().
		AssertOutputContains("acme").
		AssertOutputContains("acme.com, acme").
		AssertOutputContains("beta")
}

func TestTenantsMigrateMigratesTheNamedTenants(t *testing.T) {
	a := newApp(t, func(cfg *tenancy.Config) { cfg.MigrateOnCreate = false })
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")
	gamma := a.create(t, "gamma")

	a.Command("tenants:migrate --tenants=acme,beta").AssertSuccessful().
		AssertErrorOutputContains("Migrated tenant acme.").
		AssertErrorOutputContains("Migrated tenant beta.").
		AssertErrorOutputMissing("gamma")

	addPost(t, a.as(t, acme), "a")
	addPost(t, a.as(t, beta), "b")
	if has, _ := hasPosts(t, a, gamma); has {
		t.Fatal("gamma was migrated")
	}

	a.Command("tenants:migrate").AssertSuccessful().AssertErrorOutputContains("Migrated tenant gamma.")
	if has, _ := hasPosts(t, a, gamma); !has {
		t.Fatal("gamma wasn't migrated")
	}
	// Running again changes nothing.
	a.Command("tenants:migrate --tenants=acme").AssertSuccessful()
	if got := titles(t, a.as(t, acme)); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("acme's titles = %v", got)
	}

	a.Command("tenants:migrate --tenants=nobody").AssertFailed()
}

func TestTenantsMigrateFreshStartsTheTenantDatabasesOver(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")
	addPost(t, a.as(t, acme), "a")
	addPost(t, a.as(t, beta), "b")

	a.Command("tenants:migrate-fresh --tenants=acme").AssertSuccessful().AssertErrorOutputContains("Migrated tenant acme.")

	if got := titles(t, a.as(t, acme)); len(got) != 0 {
		t.Fatalf("acme kept %v", got)
	}
	if got := titles(t, a.as(t, beta)); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("beta's titles = %v", got)
	}
}

func TestTenantsSeedRunsTheTenantSeeders(t *testing.T) {
	a := newApp(t, func(cfg *tenancy.Config) {
		cfg.Seeders = append(cfg.Seeders, welcomeSeeder)
	})
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")

	a.Command("tenants:seed --tenants=beta").AssertSuccessful().AssertErrorOutputContains("Seeded tenant beta.")
	if got := titles(t, a.as(t, acme)); len(got) != 0 {
		t.Fatalf("acme was seeded: %v", got)
	}
	if got := titles(t, a.as(t, beta)); !slices.Equal(got, []string{"Welcome, beta"}) {
		t.Fatalf("beta's titles = %v", got)
	}

	a.Command("tenants:seed").AssertSuccessful().AssertErrorOutputContains("Seeded tenant acme.")
	if got := titles(t, a.as(t, acme)); !slices.Equal(got, []string{"Welcome, acme"}) {
		t.Fatalf("acme's titles = %v", got)
	}
	a.Command("tenants:seed --tenants=nobody").AssertFailed()
}

func hasPosts(t testing.TB, a app, tenant *tenancy.Tenant) (bool, error) {
	t.Helper()
	ctx := a.as(t, tenant)

	return dbOf(ctx).Schema().HasTable(ctx, "posts")
}
