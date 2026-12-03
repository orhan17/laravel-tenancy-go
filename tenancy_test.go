package tenancy_test

import (
	"os"
	"path/filepath"
	"testing"

	"go.laravel.com/db"
)

func TestCreateGivesATenantItsOwnMigratedDatabase(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")

	if _, err := os.Stat(filepath.Join(a.dir, "tenantacme.sqlite")); err != nil {
		t.Fatalf("the tenant's database file is missing: %v", err)
	}
	ctx := a.as(t, acme)
	if ok, err := db.From(ctx).Schema().HasTable(ctx, "posts"); err != nil || !ok {
		t.Errorf("the tenant migrations didn't run: %v, %v", ok, err)
	}
	if ok, _ := db.From(a.Context()).Schema().HasTable(a.Context(), "posts"); ok {
		t.Error("the tenant migrations ran on the central database")
	}
}

func TestEachTenantSeesOnlyItsOwnRows(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")
	beta := a.create(t, "beta", "beta.com")
	addPost(t, a.as(t, acme), "Acme's post")

	a.Get("http://acme.com/api/domain/posts").AssertOK().AssertSee("acme: Acme's post")
	a.Get("http://beta.com/api/domain/posts").AssertOK().AssertSee("beta: ")

	addPost(t, a.as(t, beta), "Beta's post")
	a.Get("http://beta.com/api/domain/posts").AssertSee("beta: Beta's post")
	a.Get("http://acme.com/api/domain/posts").AssertSee("acme: Acme's post").AssertDontSee("Beta")
}
