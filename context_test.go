package tenancy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/eventtest"
	"go.laravel.com/log"
	"go.laravel.com/queue"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

func TestCentralRevertsToTheCentralDatabase(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	ctx := a.as(t, acme)
	addPost(t, ctx, "Hello")

	if got := tenancy.Current(ctx); got == nil || got.ID != "acme" {
		t.Fatalf("Current = %v, want acme", got)
	}

	central := tenancy.Central(ctx)
	if tenancy.Current(central) != nil {
		t.Fatal("Central kept the tenant")
	}
	if has, err := db.From(central).Schema().HasTable(central, "posts"); err != nil || has {
		t.Fatalf("the central database has posts: %v, %v", has, err)
	}
	if got := titles(t, ctx); !slices.Equal(got, []string{"Hello"}) {
		t.Fatalf("the tenant context changed: %v", got)
	}
	if again := tenancy.Central(central); tenancy.Current(again) != nil {
		t.Fatal("Central of the central context has a tenant")
	}
}

func TestInitializeSwitchesFromOneTenantToAnother(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")
	addPost(t, a.as(t, acme), "Acme's")
	addPost(t, a.as(t, beta), "Beta's")

	ctx, err := tenancy.Initialize(a.as(t, acme), beta)
	if err != nil {
		t.Fatal(err)
	}

	if got := titles(t, ctx); !slices.Equal(got, []string{"Beta's"}) {
		t.Fatalf("titles = %v, want Beta's", got)
	}
	if id, _ := log.Hidden[string](ctx, "tenant"); id != "beta" {
		t.Fatalf("hidden log value = %q, want beta", id)
	}
}

func TestRunForEachRunsForEveryTenant(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme")
	a.create(t, "beta")
	tenants, err := tenancy.All(a.Context())
	if err != nil {
		t.Fatal(err)
	}

	var ran []string
	err = tenancy.RunForEach(a.Context(), tenants, func(ctx context.Context, tenant *tenancy.Tenant) error {
		addPost(t, ctx, "for "+tenant.ID)
		ran = append(ran, tenancy.Current(ctx).ID)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(ran, []string{"acme", "beta"}) {
		t.Fatalf("ran for %v", ran)
	}
	if got := titles(t, a.as(t, &tenants[1])); !slices.Equal(got, []string{"for beta"}) {
		t.Fatalf("beta's titles = %v", got)
	}

	var all []string
	err = tenancy.RunForEach(a.Context(), nil, func(ctx context.Context, tenant *tenancy.Tenant) error {
		all = append(all, tenant.ID)

		return nil
	})
	if err != nil || !slices.Equal(all, []string{"acme", "beta"}) {
		t.Fatalf("RunForEach without tenants ran for %v: %v", all, err)
	}

	stop := errors.New("stop")
	calls := 0
	err = tenancy.RunForEach(a.Context(), tenants, func(context.Context, *tenancy.Tenant) error {
		calls++

		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("RunForEach = %v after %d calls, want stop after 1", err, calls)
	}
}

func TestEachTenantHasItsOwnCache(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")
	beta := a.create(t, "beta", "beta.com")
	acmeCtx, betaCtx := a.as(t, acme), a.as(t, beta)

	if err := cache.Put(acmeCtx, "greeting", "hi from acme", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.Put(a.Context(), "greeting", "hi from central", time.Minute); err != nil {
		t.Fatal(err)
	}

	a.Get("http://acme.com/api/universal").AssertSee("cache=hi from acme")
	a.Get("http://beta.com/api/universal").AssertSee("cache=")
	a.Get("http://example.com/api/universal").AssertSee("cache=hi from central")

	if _, found, _ := cache.Get[string](betaCtx, "greeting"); found {
		t.Fatal("beta sees acme's key")
	}
	if err := cache.Forget(acmeCtx, "greeting"); err != nil {
		t.Fatal(err)
	}
	if value, _, _ := cache.Get[string](a.Context(), "greeting"); value != "hi from central" {
		t.Fatalf("forgetting acme's key changed the central one: %q", value)
	}

	if n, err := cache.IncrementOrAdd(betaCtx, "visits", 2, time.Minute); err != nil || n != 2 {
		t.Fatalf("Increment = %d, %v", n, err)
	}
	if n, err := cache.IncrementOrAdd(acmeCtx, "visits", 1, time.Minute); err != nil || n != 1 {
		t.Fatalf("acme's counter = %d, %v, want 1", n, err)
	}
}

func TestTenantLocksAreTheTenantsOwn(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")

	lock := cache.Lock(a.as(t, acme), "report", time.Minute)
	if ok, err := lock.Acquire(a.as(t, acme)); err != nil || !ok {
		t.Fatalf("acme's lock = %v, %v", ok, err)
	}
	if ok, err := cache.Lock(a.as(t, beta), "report", time.Minute).Acquire(a.as(t, beta)); err != nil || !ok {
		t.Fatalf("beta couldn't take its own lock: %v, %v", ok, err)
	}
	if ok, _ := cache.Lock(a.as(t, acme), "report", time.Minute).Acquire(a.as(t, acme)); ok {
		t.Fatal("acme took its lock twice")
	}
	if owner := lock.Owner(); owner == "" {
		t.Fatal("the lock has no owner")
	}
	if ok, err := lock.Release(a.as(t, acme)); err != nil || !ok {
		t.Fatalf("Release = %v, %v", ok, err)
	}
}

func TestFlushingATenantsCacheFails(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")

	if err := cache.Flush(a.as(t, acme)); !errors.Is(err, tenancy.ErrFlushTenantCache) {
		t.Fatalf("Flush = %v, want ErrFlushTenantCache", err)
	}
	if err := cache.Put(a.Context(), "k", "v", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(a.Context()); err != nil {
		t.Fatalf("the central Flush = %v", err)
	}
	if found, _ := cache.Has(a.Context(), "k"); found {
		t.Fatal("the central Flush kept a key")
	}
}

func TestEachTenantHasItsOwnStorage(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")

	disk, err := tenancy.Storage(a.as(t, acme))
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(a.Context(), "invoices/1.txt", []byte("acme")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "tenants", "tenantacme", "invoices", "1.txt")); err != nil {
		t.Fatal(err)
	}

	other, err := tenancy.Storage(a.as(t, beta))
	if err != nil {
		t.Fatal(err)
	}
	if found, _ := other.Exists(a.Context(), "invoices/1.txt"); found {
		t.Fatal("beta sees acme's file")
	}

	if _, err := tenancy.Storage(a.Context()); !errors.Is(err, tenancy.ErrNoTenant) {
		t.Fatalf("Storage without a tenant = %v, want ErrNoTenant", err)
	}
}

func TestJobsRunForTheTenantTheyWereDispatchedFor(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	a.create(t, "beta")

	// The sync connection stores the job's context values in its payload
	// and runs it in the central context, as a worker would.
	if _, err := queue.Dispatch(a.as(t, acme), RecordPost{Title: "queued"}); err != nil {
		t.Fatal(err)
	}

	if got := titles(t, a.as(t, acme)); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("acme's titles = %v", got)
	}
}

func TestJobRunsAJobForItsTenant(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme")

	var ran string
	queued := log.WithHidden(a.Context(), "tenant", "acme")
	err := tenancy.Job(queued, func(ctx context.Context) error {
		ran = tenancy.Current(ctx).ID

		return nil
	})
	if err != nil || ran != "acme" {
		t.Fatalf("Job = %v, ran for %q", err, ran)
	}
}

func TestJobDeletesTheJobsOfDeletedTenants(t *testing.T) {
	a := newApp(t)

	called := false
	queued := log.WithHidden(a.Context(), "tenant", "gone")
	err := tenancy.Job(queued, func(context.Context) error {
		called = true

		return nil
	})
	if err == nil || called {
		t.Fatalf("Job = %v, called = %v; want the job deleted", err, called)
	}
	if err.Error() != queue.Delete().Error() {
		t.Fatalf("Job = %v, want queue.Delete()", err)
	}
}

func TestJobRunsCentralJobsCentrally(t *testing.T) {
	a := newApp(t)
	ran := false
	err := tenancy.Job(a.Context(), func(ctx context.Context) error {
		ran = tenancy.Current(ctx) == nil

		return nil
	})
	if err != nil || !ran {
		t.Fatalf("Job = %v, ran centrally = %v", err, ran)
	}
}

func TestJobKeepsAnInitializedTenant(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	beta := a.create(t, "beta")

	ran := ""
	ctx := log.WithHidden(a.as(t, acme), "tenant", beta.ID)
	if err := tenancy.Job(ctx, func(ctx context.Context) error {
		ran = tenancy.Current(ctx).ID

		return nil
	}); err != nil || ran != "acme" {
		t.Fatalf("Job = %v, ran for %q", err, ran)
	}
}

func TestLifecycleEvents(t *testing.T) {
	a := newApp(t)
	events := eventtest.New(a.Client)

	acme := a.create(t, "acme")
	events.AssertDispatched(func(e tenancy.DatabaseCreated) bool { return e.Tenant.ID == "acme" })
	events.AssertDispatched(func(e tenancy.DatabaseMigrated) bool { return e.Tenant.ID == "acme" && e.Ran == 1 })
	events.AssertDispatched(func(e tenancy.TenantCreated) bool { return e.Tenant.ID == "acme" })
	events.AssertNotDispatched[tenancy.DatabaseSeeded]()

	a.as(t, acme)
	events.AssertDispatched(func(e tenancy.InitializingTenancy) bool { return e.Tenant.ID == "acme" })
	events.AssertDispatched(func(e tenancy.TenancyInitialized) bool { return e.Tenant.ID == "acme" })

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	events.AssertDispatched(func(e tenancy.DatabaseDeleted) bool { return e.Tenant.ID == "acme" })
	events.AssertDispatched(func(e tenancy.TenantDeleted) bool { return e.Tenant.ID == "acme" })
}

func TestBootstrappersBootstrapAndRevertInOrder(t *testing.T) {
	var seen []string
	a := newApp(t, func(cfg *tenancy.Config) {
		cfg.Bootstrappers = []tenancy.Bootstrapper{tenancy.DatabaseBootstrapper{}, tenancy.ContextBootstrapper{}, recorder{seen: &seen}}
	})
	acme := a.create(t, "acme")
	seen = nil

	ctx := a.as(t, acme)
	if !slices.Equal(seen, []string{"bootstrap acme"}) {
		t.Fatalf("seen = %v", seen)
	}
	if ctx.Value(recorderKey{}) != "acme" {
		t.Fatal("the bootstrapper's context was dropped")
	}

	central := tenancy.Central(ctx)
	if !slices.Equal(seen, []string{"bootstrap acme", "revert"}) {
		t.Fatalf("seen = %v", seen)
	}
	if central.Value(recorderKey{}) != nil {
		t.Fatal("Revert's context was dropped")
	}

	// Switching tenants reverts the first before bootstrapping the second.
	beta := a.create(t, "beta")
	seen = nil
	if _, err := tenancy.Initialize(ctx, beta); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"revert", "bootstrap beta"}) {
		t.Fatalf("seen = %v", seen)
	}
}

func TestAFailingBootstrapperFailsInitialize(t *testing.T) {
	broken := errors.New("broken")
	a := newApp(t, func(cfg *tenancy.Config) {
		cfg.Bootstrappers = []tenancy.Bootstrapper{failing{err: broken}}
		cfg.CreateDatabase = false
		cfg.MigrateOnCreate = false
	})
	acme := a.create(t, "acme")

	if _, err := tenancy.Initialize(a.Context(), acme); !errors.Is(err, broken) {
		t.Fatalf("Initialize = %v, want broken", err)
	}
	if err := tenancy.Run(a.Context(), acme, func(context.Context) error { return nil }); !errors.Is(err, broken) {
		t.Fatalf("Run = %v, want broken", err)
	}
}

type recorderKey struct{}

// recorder is a bootstrapper that records its calls.
type recorder struct{ seen *[]string }

func (r recorder) Bootstrap(ctx context.Context, tenant *tenancy.Tenant) (context.Context, error) {
	*r.seen = append(*r.seen, "bootstrap "+tenant.ID)

	return context.WithValue(ctx, recorderKey{}, tenant.ID), nil
}

func (r recorder) Revert(ctx context.Context) context.Context {
	*r.seen = append(*r.seen, "revert")

	return context.WithValue(ctx, recorderKey{}, nil)
}

type failing struct{ err error }

func (f failing) Bootstrap(ctx context.Context, _ *tenancy.Tenant) (context.Context, error) {
	return ctx, f.err
}

func (failing) Revert(ctx context.Context) context.Context { return ctx }

func TestTenantConnectionsResolveTheApplicationsMorphs(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")

	morphs := db.From(a.as(t, acme)).Morphs()
	if len(morphs) == 0 || !slices.Equal(morphs, db.From(a.Context()).Morphs()) {
		t.Fatalf("the tenant's morphs = %v, want the central ones", morphs)
	}
}
