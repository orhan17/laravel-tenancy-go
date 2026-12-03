package tenancy

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"

	"go.laravel.com/web"
)

// Identify is a middleware that finds the request's tenant and initializes
// tenancy for it. A request whose tenant it can't find gets a 404.
type Identify struct {
	by   string
	find func(r *web.Request) (*Tenant, error)
	// named returns the tenant ID that the request names, for the
	// middleware that read it from the request rather than its host.
	named     func(r *web.Request) string
	universal bool
}

// Universal returns a copy of the middleware that lets central requests
// through in the central context, so one route serves both the central
// application and the tenants. For domain and subdomain identification, a
// central request is one for a central domain. For path and request data
// identification, which run on the central domains, it is one that names
// no tenant.
func (i Identify) Universal() Identify {
	i.universal = true

	return i
}

func (i Identify) Handle(r *web.Request, next web.Next) *web.Response {
	if i.universal && i.central(r) {
		return next(r)
	}

	tenant, err := i.find(r)
	if err != nil {
		return web.Fail(err)
	}

	ctx, err := Initialize(r, tenant)
	if err != nil {
		return web.Fail(err)
	}

	return next(r.WithContext(ctx))
}

// central reports whether a universal route serves r in the central
// context.
func (i Identify) central(r *web.Request) bool {
	if i.named != nil {
		return i.named(r) == ""
	}

	return isCentral(r, hostname(r))
}

// ByDomain identifies the tenant by the request's whole host, such as
// acme.com, among the tenants' domains.
func ByDomain() Identify {
	return Identify{by: "domain", find: func(r *web.Request) (*Tenant, error) {
		return FindByDomain(r, hostname(r))
	}}
}

// BySubdomain identifies the tenant by the subdomain of a central domain,
// such as acme of acme.example.com, among the tenants' domains. A host that
// isn't a subdomain of a central domain gets a 404.
func BySubdomain() Identify {
	return Identify{by: "subdomain", find: func(r *web.Request) (*Tenant, error) {
		sub, ok := subdomain(r, hostname(r))
		if !ok {
			return nil, &NotFoundError{By: "subdomain"}
		}

		return FindByDomain(r, sub)
	}}
}

// ByDomainOrSubdomain identifies the tenant by its subdomain on the central
// domains, and by its domain elsewhere.
func ByDomainOrSubdomain() Identify {
	return Identify{by: "domain or subdomain", find: func(r *web.Request) (*Tenant, error) {
		host := hostname(r)
		if sub, ok := subdomain(r, host); ok {
			return FindByDomain(r, sub)
		}

		return FindByDomain(r, host)
	}}
}

// ByPath identifies the tenant by its ID in the route's {tenant} parameter,
// such as /acme/dashboard on a route registered as /{tenant}/dashboard.
func ByPath() Identify {
	return byID("path", func(r *web.Request) string { return r.PathValue("tenant") })
}

// byID identifies the tenant by the ID that named reads from the request.
func byID(by string, named func(r *web.Request) string) Identify {
	return Identify{by: by, named: named, find: func(r *web.Request) (*Tenant, error) {
		id := named(r)
		if id == "" {
			return nil, &NotFoundError{By: by}
		}

		return Find(r, id)
	}}
}

// ByRequestData identifies the tenant by its ID in the X-Tenant header, the
// tenant query parameter or the tenant cookie, in that order, which suits
// APIs and single-page applications.
func ByRequestData() Identify {
	return byID("request data", func(r *web.Request) string {
		if id := r.Header.Get("X-Tenant"); id != "" {
			return id
		}
		if id := r.URL.Query().Get("tenant"); id != "" {
			return id
		}
		if cookie, err := r.Cookie("tenant"); err == nil {
			return cookie.Value
		}

		return ""
	})
}

// sessionTenant is the session key that holds the tenant a session belongs
// to, as in stancl/tenancy.
const sessionTenant = "_tenant_id"

// ScopeSessions is a middleware that keeps each session to one tenant. A
// session that a tenant's request started answers 403 to another tenant's
// requests, since its user ID would name another user in that tenant's
// database. Put it after StartSession and the identification middleware.
// Domain identification needs it only when tenants share a session cookie,
// such as subdomains with a cookie for the parent domain, while path and
// request data identification always do. Central requests are let through.
type ScopeSessions struct{}

func (ScopeSessions) Handle(r *web.Request, next web.Next) *web.Response {
	tenant := Current(r)
	if tenant == nil {
		return next(r)
	}

	s := r.Session()
	owner, ok := s.Value[string](sessionTenant)
	switch {
	case !ok:
		s.Put(sessionTenant, tenant.ID)
	case owner != tenant.ID:
		return web.Abort(http.StatusForbidden)
	}

	return next(r)
}

// PreventCentralAccess is a middleware that answers 404 to requests for the
// central domains, so tenant routes stay off them.
type PreventCentralAccess struct{}

func (PreventCentralAccess) Handle(r *web.Request, next web.Next) *web.Response {
	if isCentral(r, hostname(r)) {
		return web.Abort(http.StatusNotFound)
	}

	return next(r)
}

// CentralOnly is a middleware that answers 404 to requests that aren't for
// a central domain, so central routes stay off tenants' domains.
type CentralOnly struct{}

func (CentralOnly) Handle(r *web.Request, next web.Next) *web.Response {
	if !isCentral(r, hostname(r)) {
		return web.Abort(http.StatusNotFound)
	}

	return next(r)
}

// hostname returns the request's host without its port, lowercased.
func hostname(r *web.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}

	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func isCentral(ctx context.Context, host string) bool {
	return slices.Contains(from(ctx).cfg.CentralDomains, host)
}

// subdomain returns the one-label subdomain of a central domain in host.
func subdomain(ctx context.Context, host string) (string, bool) {
	for _, central := range from(ctx).cfg.CentralDomains {
		sub, ok := strings.CutSuffix(host, "."+central)
		if ok && sub != "" && !strings.Contains(sub, ".") {
			return sub, true
		}
	}

	return "", false
}

var (
	_ web.Middleware = Identify{}
	_ web.Middleware = ScopeSessions{}
)
