package tenancy_test

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

// Post is a tenant's row.
type Post struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func createPostsTable(ctx context.Context) error {
	return schema.Create(ctx, "posts", func(table *schema.Blueprint) {
		table.ID()
		table.String("title")
		table.Timestamps()
	})
}

var tenantMigrations = []db.Migration{{Name: "2026_01_01_000000_create_posts_table", Run: createPostsTable}}

var drivers = []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver}

// app is an application under test with its directory.
type app struct {
	*laraveltest.Client
	dir string
}

// newApp builds an application whose central database is a SQLite file in a
// temporary directory, so the tenants' databases go next to it. Its central
// domain is example.com.
func newApp(t testing.TB, configure ...func(cfg *tenancy.Config)) app {
	t.Helper()

	return newAppWith(t, nil, configure...)
}

// newAppWith is newApp with more environment variables.
func newAppWith(t testing.TB, vars map[string]string, configure ...func(cfg *tenancy.Config)) app {
	t.Helper()

	dir := t.TempDir()
	configure = append([]func(cfg *tenancy.Config){func(cfg *tenancy.Config) {
		cfg.Drivers = drivers
		cfg.Migrations = tenantMigrations
	}}, configure...)

	env := map[string]string{
		"APP_URL":              "https://example.com",
		"DATABASE_URL":         "sqlite:" + filepath.Join(dir, "central.sqlite"),
		"CACHE_STORE":          "tenant",
		"TENANCY_CACHE_STORE":  "memory",
		"TENANCY_STORAGE_ROOT": filepath.Join(dir, "tenants"),
		"QUEUE_CONNECTION":     "sync",
	}
	maps.Copy(env, vars)

	client := laraveltest.New(t, laravel.Options{
		Drivers:  drivers,
		Jobs:     []any{RecordPost{}, ShowPost{}},
		Morphs:   []any{Post{}},
		Packages: []laravel.Package{tenancy.New(configure...)},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Middleware(tenancy.ByDomain()).Get("/domain/posts", posts)
				route.Middleware(tenancy.ByDomain()).Post("/domain/posts", createPost)
				route.Middleware(tenancy.BySubdomain()).Get("/subdomain/posts", posts)
				route.Middleware(tenancy.ByDomainOrSubdomain()).Get("/either/posts", posts)
				route.Middleware(tenancy.ByPath()).Get("/path/{tenant}/posts", posts)
				route.Middleware(tenancy.ByRequestData()).Get("/data/posts", posts)
				route.Middleware(tenancy.ByDomain().Universal()).Get("/universal", whoami)
				route.Middleware(tenancy.PreventCentralAccess{}, tenancy.ByDomain()).Get("/tenant-only", whoami)
				route.Middleware(tenancy.CentralOnly{}).Get("/central-only", whoami)
				route.Middleware(tenancy.ByRequestData().Universal()).Get("/data-universal", whoami)
				route.Middleware(tenancy.ByPath().Universal()).Get("/path-universal", whoami)
				route.Middleware(tenancy.ByPath().Universal()).Get("/path-universal/{tenant}", whoami)
				route.Middleware(tenancy.ByRequestData()).Get("/notes/{note}", showNote)
			},
			Web: func(route *routing.Router, _ *config.Config) {
				route.Middleware(tenancy.ByPath(), tenancy.ScopeSessions{}).Get("/scoped/{tenant}", whoami)
				route.Middleware(tenancy.ScopeSessions{}).Get("/scoped", whoami)
			},
		},
	}, laraveltest.Env(env), laraveltest.RefreshDatabase)

	return app{Client: client, dir: dir}
}

// create creates a tenant with id and domains.
func (a app) create(t testing.TB, id string, domains ...string) *tenancy.Tenant {
	t.Helper()

	tenant := &tenancy.Tenant{ID: id}
	if err := tenancy.Create(a.Context(), tenant, domains...); err != nil {
		t.Fatal(err)
	}

	return tenant
}

// as returns the test client's context initialized for tenant.
func (a app) as(t testing.TB, tenant *tenancy.Tenant) context.Context {
	t.Helper()

	ctx, err := tenancy.Initialize(a.Context(), tenant)
	if err != nil {
		t.Fatal(err)
	}

	return ctx
}

// addPost adds a post to the database ctx runs on.
func addPost(t testing.TB, ctx context.Context, title string) {
	t.Helper()

	if err := db.Table("posts").Insert(ctx, db.Values{"title": title, "created_at": time.Now(), "updated_at": time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// posts answers with the tenant and its posts' titles.
func posts(r *web.Request) *web.Response {
	titles, err := db.Select[string](r, "select title from posts order by id")
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(fmt.Sprintf("%s: %s", tenancy.Current(r).ID, strings.Join(titles, ", ")))
}

func createPost(r *web.Request) *web.Response {
	if err := db.Table("posts").Insert(r, db.Values{"title": r.FormValue("title"), "created_at": time.Now(), "updated_at": time.Now()}); err != nil {
		return web.Fail(err)
	}

	return web.Text("created")
}

// whoami answers with the request's tenant, or central, and the tenant in
// its log values and cache.
func whoami(r *web.Request) *web.Response {
	id := "central"
	if tenant := tenancy.Current(r); tenant != nil {
		id = tenant.ID
	}
	logged := ""
	if value, ok := log.Value(r, "tenant"); ok {
		logged = value.String()
	}
	cached, _, _ := cache.Get[string](r, "greeting")

	return web.Text(fmt.Sprintf("%s|log=%s|cache=%s", id, logged, cached))
}

// showNote answers with the body of the request tenant's note.
func showNote(r *web.Request) *web.Response {
	note, err := tenancy.FromRoute[Note](r, "note")
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(note.Body)
}

// titles returns the titles of the posts in the database ctx runs on.
func titles(t testing.TB, ctx context.Context) []string {
	t.Helper()

	titles, err := db.Select[string](ctx, "select title from posts order by id")
	if err != nil {
		t.Fatal(err)
	}

	return titles
}

// RecordPost is a job that adds a post for the tenant it was dispatched for.
type RecordPost struct {
	Title string
}

func (j RecordPost) Handle(ctx context.Context) error {
	return db.Table("posts").Insert(ctx, db.Values{"title": j.Title, "created_at": time.Now(), "updated_at": time.Now()})
}

func (RecordPost) Middleware() []queue.Middleware { return []queue.Middleware{tenancy.Job} }

// welcomeSeeder adds a welcome post.
var welcomeSeeder = laravel.Seeder{Name: "welcome", Run: func(ctx context.Context) error {
	return db.Table("posts").Insert(ctx, db.Values{"title": "Welcome, " + tenancy.Current(ctx).ID, "created_at": time.Now(), "updated_at": time.Now()})
}}

// dbOf returns the database ctx runs on.
func dbOf(ctx context.Context) *db.DB { return db.From(ctx) }
