package tenancy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
	"go.laravel.com/schema"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// Note is a row of a table that every tenant shares.
type Note struct {
	ID        int64     `json:"id"`
	TenantID  string    `json:"tenant_id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (n *Note) Creating(ctx context.Context) error { return tenancy.Fill(ctx, &n.TenantID) }

func sharedApp(t *testing.T) app {
	t.Helper()

	a := newAppWith(t, map[string]string{"TENANCY_DATABASE": "shared"})
	err := schema.Create(a.Context(), "notes", func(table *schema.Blueprint) {
		table.ID()
		table.String("tenant_id")
		table.String("body")
		table.Timestamps()
	})
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func TestSharedTenantsKeepTheirRowsInTheCentralDatabase(t *testing.T) {
	a := sharedApp(t)
	acme := a.create(t, "acme", "acme.com")
	beta := a.create(t, "beta")

	if _, err := os.Stat(filepath.Join(a.dir, "tenantacme.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a shared tenant got a database: %v", err)
	}

	acmeCtx, betaCtx := a.as(t, acme), a.as(t, beta)
	for _, body := range []string{"one", "two"} {
		if err := model.Create(acmeCtx, &Note{Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if err := model.Create(betaCtx, &Note{Body: "beta's"}); err != nil {
		t.Fatal(err)
	}
	a.AssertDatabaseHas("notes", db.Values{"tenant_id": "acme", "body": "one"})

	if notes, err := tenancy.Query[Note](acmeCtx).Get(acmeCtx); err != nil || len(notes) != 2 {
		t.Fatalf("acme's notes = %v, %v", notes, err)
	}
	if notes, err := model.Query[Note]().Scope(tenancy.Scope[Note](betaCtx)).Get(betaCtx); err != nil || len(notes) != 1 || notes[0].Body != "beta's" {
		t.Fatalf("beta's notes = %v, %v", notes, err)
	}
	if notes, err := tenancy.Query[Note](a.Context()).Get(a.Context()); err != nil || len(notes) != 0 {
		t.Fatalf("the central context sees %v, %v", notes, err)
	}

	// A row that names its tenant keeps it, and a central row needs one.
	if err := model.Create(a.Context(), &Note{TenantID: "beta", Body: "from admin"}); err != nil {
		t.Fatal(err)
	}
	if err := model.Create(a.Context(), &Note{Body: "nobody's"}); !errors.Is(err, tenancy.ErrNoTenant) {
		t.Fatalf("a central row without a tenant = %v, want ErrNoTenant", err)
	}

	if err := tenancy.Delete(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	a.AssertDatabaseMissing("tenants", db.Values{"id": "acme"})
}

func TestRegisterRejectsABadConfiguration(t *testing.T) {
	for name, tc := range map[string]struct {
		env       map[string]string
		configure func(cfg *tenancy.Config)
	}{
		"database mode":      {env: map[string]string{"TENANCY_DATABASE": "sideways"}},
		"tenant cache store": {env: map[string]string{"TENANCY_CACHE_STORE": "tenant"}},
		"bootstrapper":       {configure: func(cfg *tenancy.Config) { cfg.Bootstrappers = []tenancy.Bootstrapper{nil} }},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"APP_URL": "https://example.com", "DATABASE_URL": "sqlite:" + filepath.Join(t.TempDir(), "c.sqlite")}
			for k, v := range tc.env {
				env[k] = v
			}
			var configure []func(*tenancy.Config)
			if tc.configure != nil {
				configure = append(configure, tc.configure)
			}

			_, err := laravel.New(laravel.Options{
				Env:      config.NewEnv(env),
				Drivers:  []db.Driver{sqlite.Driver},
				Packages: []laravel.Package{tenancy.New(configure...)},
			})
			if err == nil {
				t.Fatal("New succeeded")
			}
		})
	}
}
