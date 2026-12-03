package tenancy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"
)

func TestTargetCopiesTheTemplateWithTheTenantsDatabase(t *testing.T) {
	acme := &Tenant{ID: "acme"}

	for name, tc := range map[string]struct {
		mode, template string
		url, file      string
		init           []string
	}{
		"postgres":        {mode: Separate, template: "postgres://u:p@db:5432/app?sslmode=disable", url: "postgres://u:p@db:5432/tenantacme?sslmode=disable"},
		"postgresql":      {mode: Separate, template: "postgresql://db/app", url: "postgresql://db/tenantacme"},
		"mysql":           {mode: Separate, template: "mysql://u:p@db:3306/app?parseTime=true", url: "mysql://u:p@db:3306/tenantacme?parseTime=true"},
		"mariadb":         {mode: Separate, template: "mariadb://db/app", url: "mariadb://db/tenantacme"},
		"schema":          {mode: Schema, template: "postgres://db/app", url: "postgres://db/app", init: []string{`set search_path to "tenantacme"`}},
		"sqlite absolute": {mode: Separate, template: "sqlite:/data/app.sqlite", url: "sqlite:/data/tenantacme.sqlite", file: "/data/tenantacme.sqlite"},
		"sqlite relative": {mode: Separate, template: "sqlite://storage/app.sqlite?_pragma=busy_timeout(5000)", url: "sqlite:storage/tenantacme.sqlite?_pragma=busy_timeout(5000)", file: "/app/storage/tenantacme.sqlite"},
		"sqlite scheme":   {mode: Separate, template: "SQLite:/data/app.sqlite", url: "sqlite:/data/tenantacme.sqlite", file: "/data/tenantacme.sqlite"},
	} {
		t.Run(name, func(t *testing.T) {
			tenancy := &Tenancy{cfg: Config{Database: tc.mode, TemplateURL: tc.template, Prefix: "tenant", MaxConnections: 3}, root: "/app"}

			target, err := tenancy.target(acme)
			if err != nil {
				t.Fatal(err)
			}
			if target.cfg.URL != tc.url || target.file != tc.file || !slices.Equal(target.cfg.Init, tc.init) {
				t.Fatalf("target = %q %q %v, want %q %q %v", target.cfg.URL, target.file, target.cfg.Init, tc.url, tc.file, tc.init)
			}
			if target.cfg.Name != "tenant:acme" || target.cfg.MaxConnections != 3 || target.cfg.BasePath != "/app" || target.name != "tenantacme" {
				t.Fatalf("target = %+v", target)
			}
		})
	}
}

func TestTargetRejectsTemplatesItCantCopy(t *testing.T) {
	acme := &Tenant{ID: "acme"}

	for name, tc := range map[string]struct {
		mode, template, want string
	}{
		"empty":         {mode: Separate, template: "", want: "neither is a database URL"},
		"memory":        {mode: Separate, template: "sqlite::memory:", want: "in-memory"},
		"no path":       {mode: Separate, template: "sqlite:", want: "in-memory"},
		"sqlite schema": {mode: Schema, template: "sqlite:/data/app.sqlite", want: "schemas need PostgreSQL"},
		"mysql schema":  {mode: Schema, template: "mysql://db/app", want: "schemas need PostgreSQL, but the template database is mysql"},
		"unknown":       {mode: Separate, template: "oracle://db/app", want: "not oracle ones"},
		"bad url":       {mode: Separate, template: "postgres://db:port/app", want: "isn't valid"},
	} {
		t.Run(name, func(t *testing.T) {
			tenancy := &Tenancy{cfg: Config{Database: tc.mode, TemplateURL: tc.template, Prefix: "tenant"}}

			if _, err := tenancy.target(acme); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("target = %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestDatabaseForReplacesTheTemplate(t *testing.T) {
	tenancy := &Tenancy{cfg: Config{TemplateURL: "sqlite::memory:", Prefix: "tenant", IdleTimeout: time.Minute, DatabaseFor: func(tenant *Tenant) (db.Config, error) {
		return db.Config{URL: "Postgres://shard-2/" + tenant.ID}, nil
	}}}

	target, err := tenancy.target(&Tenant{ID: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	// The URL names the database that Create creates and Delete drops.
	if target.cfg.URL != "Postgres://shard-2/acme" || target.scheme != "postgres" || target.name != "acme" ||
		target.cfg.Name != "tenant:acme" || target.cfg.IdleTimeout != time.Minute {
		t.Fatalf("target = %+v", target)
	}

	if _, err := tenancy.target(&Tenant{ID: "../x"}); err == nil {
		t.Fatal("DatabaseFor skipped the name check")
	}
}

func TestDatabaseForTargets(t *testing.T) {
	init := []string{"set statement_timeout to 5000"}
	for name, tc := range map[string]struct {
		mode string
		cfg  db.Config
		want target
		err  string
	}{
		"server without a database": {mode: Separate, cfg: db.Config{URL: "mysql://root@shard"}, want: target{scheme: "mysql", name: "tenantacme"}},
		"schema":                    {mode: Schema, cfg: db.Config{URL: "postgres://shard/app", Init: init}, want: target{scheme: "postgres", name: "tenantacme"}},
		"schema on mysql":           {mode: Schema, cfg: db.Config{URL: "mysql://shard/app"}, err: "need PostgreSQL"},
		"sqlite file":               {mode: Separate, cfg: db.Config{URL: "sqlite:tenants/acme.sqlite?_fk=1"}, want: target{scheme: "sqlite", name: "tenantacme", file: "/app/tenants/acme.sqlite"}},
		"sqlite absolute":           {mode: Separate, cfg: db.Config{URL: "sqlite:///data/acme.sqlite", BasePath: "/other"}, want: target{scheme: "sqlite", name: "tenantacme", file: "/data/acme.sqlite"}},
		"sqlite in memory":          {mode: Separate, cfg: db.Config{URL: "sqlite::memory:"}, err: "in-memory"},
		"bad url":                   {mode: Separate, cfg: db.Config{URL: "postgres://db:port/app"}, err: "isn't valid"},
		"bad name":                  {mode: Separate, cfg: db.Config{URL: "postgres://shard/a;b"}, err: "can't name a database"},
	} {
		t.Run(name, func(t *testing.T) {
			tenancy := &Tenancy{root: "/app", cfg: Config{Database: tc.mode, Prefix: "tenant", DatabaseFor: func(*Tenant) (db.Config, error) {
				return tc.cfg, nil
			}}}

			got, err := tenancy.target(&Tenant{ID: "acme"})
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one with %q", err, tc.err)
				}

				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.scheme != tc.want.scheme || got.name != tc.want.name || got.file != tc.want.file {
				t.Fatalf("target = %+v", got)
			}
			if tc.mode == Schema {
				if !slices.Equal(got.cfg.Init, []string{init[0], `set search_path to "tenantacme"`}) || len(init) != 1 {
					t.Fatalf("Init = %q, the configuration's = %q", got.cfg.Init, init)
				}
			}
		})
	}

	failing := &Tenancy{cfg: Config{DatabaseFor: func(*Tenant) (db.Config, error) { return db.Config{}, errors.New("no shard") }}}
	if _, err := failing.target(&Tenant{ID: "acme"}); err == nil || err.Error() != "no shard" {
		t.Fatalf("err = %v", err)
	}
}

func TestQuote(t *testing.T) {
	for scheme, want := range map[string]string{"mysql": "`t1`", "mariadb": "`t1`", "postgres": `"t1"`, "postgresql": `"t1"`, "sqlite": `"t1"`} {
		if got := quote(scheme, "t1"); got != want {
			t.Errorf("quote(%s) = %s, want %s", scheme, got, want)
		}
	}
}

func TestDatabaseNames(t *testing.T) {
	tenancy := &Tenancy{cfg: Config{Prefix: "tenant", Suffix: "_db"}}

	for id, ok := range map[string]bool{
		"acme": true, "ACME-1_x": true, strings.Repeat("a", 54): true, strings.Repeat("a", 55): false,
		"": true, "a.b": false, "a b": false, "a/b": false, "é": false, "a\nb": false,
	} {
		_, err := tenancy.databaseName(&Tenant{ID: id})
		if (err == nil) != ok {
			t.Errorf("databaseName(%q) = %v, want ok %v", id, err, ok)
		}
	}
}

func TestHostAndSplit(t *testing.T) {
	for in, want := range map[string]string{"https://Example.com:8443/x": "Example.com", "example.com": "example.com", "": "", "/path": ""} {
		if got := host(in); got != want {
			t.Errorf("host(%q) = %q, want %q", in, got, want)
		}
	}
	if got := split(" a.com, ,B.com ,"); !slices.Equal(got, []string{"a.com", "b.com"}) {
		t.Errorf("split = %q", got)
	}
}

func TestHostname(t *testing.T) {
	for in, want := range map[string]string{"ACME.com.": "acme.com", "Acme.com:8080": "acme.com", "acme.com": "acme.com", "[::1]:80": "::1"} {
		r := &web.Request{Request: httptest.NewRequest(http.MethodGet, "/", nil)}
		r.Host = in
		if got := hostname(r); got != want {
			t.Errorf("hostname(%q) = %q, want %q", in, got, want)
		}
	}
}
