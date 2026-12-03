package tenancy_test

import (
	"testing"

	tenancy "github.com/orhan17/laravel-tenancy-go"
)

func TestByDomainIdentifiesTheTenantByTheRequestHost(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme", "acme.com")
	addPost(t, a.as(t, acme), "Hello")

	a.Get("http://acme.com/api/domain/posts").AssertOK().AssertSee("acme: Hello")
	a.Get("http://ACME.com:8080/api/domain/posts").AssertOK().AssertSee("acme: Hello")
	a.Get("http://other.com/api/domain/posts").AssertNotFound()
	a.Get("http://example.com/api/domain/posts").AssertNotFound()
}

func TestBySubdomainIdentifiesTheTenantByItsSubdomainOfACentralDomain(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme")

	a.Get("http://acme.example.com/api/subdomain/posts").AssertOK().AssertSee("acme: ")
	a.Get("http://x.acme.example.com/api/subdomain/posts").AssertNotFound()
	a.Get("http://acme.other.com/api/subdomain/posts").AssertNotFound()
	a.Get("http://example.com/api/subdomain/posts").AssertNotFound()
	a.Get("http://beta.example.com/api/subdomain/posts").AssertNotFound()

	// A subdomain is one label: x.acme.example.com isn't the domain x.acme.
	other := a.create(t, "other")
	if err := tenancy.AddDomain(a.Context(), other, "x.acme"); err != nil {
		t.Fatal(err)
	}
	a.Get("http://x.acme.example.com/api/subdomain/posts").AssertNotFound()
}

func TestByDomainOrSubdomainTakesEither(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme", "acme.com")

	a.Get("http://acme.example.com/api/either/posts").AssertOK().AssertSee("acme: ")
	a.Get("http://acme.com/api/either/posts").AssertOK().AssertSee("acme: ")
	a.Get("http://acme.other.com/api/either/posts").AssertNotFound()
}

func TestByPathTakesTheTenantRouteParameter(t *testing.T) {
	a := newApp(t)
	acme := a.create(t, "acme")
	addPost(t, a.as(t, acme), "Hi")

	a.Get("http://example.com/api/path/acme/posts").AssertOK().AssertSee("acme: Hi")
	a.Get("http://example.com/api/path/nobody/posts").AssertNotFound()
}

func TestByRequestDataTakesTheHeaderTheQueryOrTheCookie(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme")
	a.create(t, "beta")

	a.WithHeader("X-Tenant", "acme").Get("http://example.com/api/data/posts").AssertOK().AssertSee("acme: ")
	a.Get("http://example.com/api/data/posts?tenant=beta").AssertOK().AssertSee("beta: ")
	a.WithCookie("tenant", "acme").Get("http://example.com/api/data/posts").AssertOK().AssertSee("acme: ")
	a.WithHeader("X-Tenant", "beta").Get("http://example.com/api/data/posts?tenant=acme").AssertOK().AssertSee("beta: ")
	a.Get("http://example.com/api/data/posts").AssertNotFound()
	a.Get("http://example.com/api/data/posts?tenant=nobody").AssertNotFound()
}

func TestUniversalRoutesServeTheCentralDomainsToo(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme.com")

	a.Get("http://acme.com/api/universal").AssertOK().AssertSee("acme|log=acme|")
	a.Get("http://example.com/api/universal").AssertOK().AssertSee("central|log=|")
	a.Get("http://other.com/api/universal").AssertNotFound()
}

func TestPreventCentralAccessAndCentralOnly(t *testing.T) {
	a := newApp(t)
	a.create(t, "acme", "acme.com")

	a.Get("http://example.com/api/tenant-only").AssertNotFound()
	a.Get("http://acme.com/api/tenant-only").AssertOK().AssertSee("acme")

	a.Get("http://example.com/api/central-only").AssertOK().AssertSee("central")
	a.Get("http://acme.com/api/central-only").AssertNotFound()
}

func TestCentralDomainsComeFromTheEnvironment(t *testing.T) {
	a := newAppWith(t, map[string]string{"TENANCY_CENTRAL_DOMAINS": "app.test, admin.test"})
	a.create(t, "acme", "acme")

	a.Get("http://admin.test/api/central-only").AssertOK()
	a.Get("http://example.com/api/central-only").AssertNotFound()
	a.Get("http://acme.app.test/api/subdomain/posts").AssertOK().AssertSee("acme: ")
}
