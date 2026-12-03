package tenancy_test

import (
	"context"
	"sync"
	"testing"

	"go.laravel.com/model"
	"go.laravel.com/queue"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// ShowPost is a tenant job that keeps the post's ID, as the README asks,
// and reads the post in Handle, where the tenant is initialized.
type ShowPost struct {
	PostID int64
}

var seen struct {
	sync.Mutex
	titles []string
}

func (j ShowPost) Handle(ctx context.Context) error {
	post, err := model.Find[Post](ctx, j.PostID)
	if err != nil {
		return err
	}
	seen.Lock()
	defer seen.Unlock()
	seen.titles = append(seen.titles, tenancy.Current(ctx).ID+": "+post.Title)

	return nil
}

func (ShowPost) Middleware() []queue.Middleware { return []queue.Middleware{tenancy.Job} }

// A real worker, unlike the sync connection, decodes a job before its
// middleware runs. A job that keeps an ID reads the tenant's row, even when
// the central database has a row with the same ID.
func TestAWorkerRunsJobsOnTheTenantsDatabase(t *testing.T) {
	a := newAppWith(t, map[string]string{"QUEUE_CONNECTION": "database"})
	if err := queue.CreateTables(a.Context()); err != nil {
		t.Fatal(err)
	}
	acme := a.create(t, "acme")
	if err := createPostsTable(a.Context()); err != nil {
		t.Fatal(err)
	}
	addPost(t, a.Context(), "central row")
	addPost(t, a.as(t, acme), "acme's row")

	if _, err := queue.Dispatch(a.as(t, acme), ShowPost{PostID: 1}); err != nil {
		t.Fatal(err)
	}

	ctx := a.Context()
	worker, err := queue.From(ctx).Worker("database")
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := worker.Reserve(ctx, []string{"default"})
	if err != nil || reserved == nil {
		t.Fatalf("reserved %v, %v", reserved, err)
	}
	if _, err := worker.Process(ctx, reserved); err != nil {
		t.Fatal(err)
	}

	seen.Lock()
	defer seen.Unlock()
	if len(seen.titles) != 1 || seen.titles[0] != "acme: acme's row" {
		t.Fatalf("the job saw %q", seen.titles)
	}
}

// A tenant whose tenancy_db_name changed gets the new database, not the
// pool of the old one.
func TestANewDatabaseNameOpensANewPool(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	addPost(t, a.as(t, acme), "old database")

	acme.Set("tenancy_db_name", "acmemoved")
	if err := tenancy.CreateDatabase(a.Context(), acme); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.Migrate(a.Context(), acme); err != nil {
		t.Fatal(err)
	}

	if got := titles(t, a.as(t, acme)); len(got) != 0 {
		t.Fatalf("acme still reads %v", got)
	}
}
