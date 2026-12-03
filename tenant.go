package tenancy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

// Tenant is a tenant, a row of the central tenants table. Its ID is a
// version 7 UUID unless you set one. Data holds the tenant's other
// attributes as JSON, as in stancl/tenancy.
type Tenant struct {
	ID        string                   `json:"id" db:",uuid"`
	Data      *db.JSON[map[string]any] `json:"data"`
	CreatedAt time.Time                `json:"created_at"`
	UpdatedAt time.Time                `json:"updated_at"`
}

// Get returns the tenant's attribute key from Data, or nil.
func (t *Tenant) Get(key string) any {
	if t.Data == nil {
		return nil
	}

	return t.Data.V[key]
}

// Set sets the tenant's attribute key in Data. Save stores it.
func (t *Tenant) Set(key string, value any) {
	if t.Data == nil {
		t.Data = &db.JSON[map[string]any]{V: map[string]any{}}
	}
	if t.Data.V == nil {
		t.Data.V = map[string]any{}
	}
	t.Data.V[key] = value
}

// Domain is a domain or subdomain that identifies a tenant, a row of the
// central domains table. A subdomain is stored without the central domain:
// acme for acme.example.com.
type Domain struct {
	ID        int64     `json:"id"`
	Domain    string    `json:"domain"`
	TenantID  string    `json:"tenant_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NotFoundError is the error of a tenant that doesn't exist, or of a request
// that names no tenant. A handler that fails with it answers 404.
type NotFoundError struct {
	// By is how the tenant was looked for, such as "domain".
	By string
	// Value is what was looked for, such as the domain.
	Value string
}

func (e *NotFoundError) Error() string {
	if e.Value == "" {
		return fmt.Sprintf("tenancy: the request identifies no tenant by %s", e.By)
	}

	return fmt.Sprintf("tenancy: no tenant has the %s %q", e.By, e.Value)
}

// StatusCode makes a handler that fails with the error answer 404.
func (e *NotFoundError) StatusCode() int { return http.StatusNotFound }

// DomainTakenError is the error of adding a domain that another tenant has.
type DomainTakenError struct {
	Domain string
}

func (e *DomainTakenError) Error() string {
	return fmt.Sprintf("tenancy: the domain %q belongs to another tenant", e.Domain)
}

// StatusCode makes a handler that fails with the error answer 422.
func (e *DomainTakenError) StatusCode() int { return http.StatusUnprocessableEntity }

// Find returns the tenant whose ID is id, or a *NotFoundError.
func Find(ctx context.Context, id string) (*Tenant, error) {
	ctx = Central(ctx)
	if t := from(ctx); t.cfg.CacheResolvers > 0 {
		return remember(ctx, "id:"+id, func() (*Tenant, error) { return find(ctx, id) })
	}

	return find(ctx, id)
}

func find(ctx context.Context, id string) (*Tenant, error) {
	tenant, err := model.Query[Tenant]().WhereEq("id", id).First(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &NotFoundError{By: "id", Value: id}
	}
	if err != nil {
		return nil, err
	}

	return &tenant, nil
}

// FindByDomain returns the tenant that domain, or a subdomain stored without
// the central domain, belongs to, or a *NotFoundError.
func FindByDomain(ctx context.Context, domain string) (*Tenant, error) {
	ctx = Central(ctx)
	domain = strings.ToLower(domain)
	find := func() (*Tenant, error) {
		row, err := model.Query[Domain]().WhereEq("domain", domain).First(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &NotFoundError{By: "domain", Value: domain}
		}
		if err != nil {
			return nil, err
		}

		return find(ctx, row.TenantID)
	}
	if t := from(ctx); t.cfg.CacheResolvers > 0 {
		return remember(ctx, "domain:"+domain, find)
	}

	return find()
}

// All returns every tenant, oldest first.
func All(ctx context.Context) ([]Tenant, error) {
	return model.Query[Tenant]().OrderBy("created_at").OrderBy("id").Get(Central(ctx))
}

// Domains returns the tenant's domains.
func Domains(ctx context.Context, tenant *Tenant) ([]Domain, error) {
	return model.Query[Domain]().WhereEq("tenant_id", tenant.ID).OrderBy("id").Get(Central(ctx))
}

// AddDomain gives the tenant a domain, or a subdomain without the central
// domain. A domain another tenant has fails with a *DomainTakenError.
func AddDomain(ctx context.Context, tenant *Tenant, domain string) error {
	ctx = Central(ctx)
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !domainPattern.MatchString(domain) {
		return fmt.Errorf("tenancy: %q isn't a domain or a subdomain", domain)
	}

	if reserved(ctx, domain) {
		return &DomainTakenError{Domain: domain}
	}

	taken, err := model.Query[Domain]().WhereEq("domain", domain).Exists(ctx)
	if err != nil {
		return err
	}
	if taken {
		return &DomainTakenError{Domain: domain}
	}

	// Another request may have taken it since.
	if err := model.Create(ctx, &Domain{Domain: domain, TenantID: tenant.ID}); db.IsUniqueViolation(err) {
		return &DomainTakenError{Domain: domain}
	} else if err != nil {
		return err
	}

	return forget(ctx, "domain:"+domain)
}

// RemoveDomain takes a domain from the tenant it belongs to.
func RemoveDomain(ctx context.Context, domain string) error {
	ctx = Central(ctx)
	domain = strings.ToLower(strings.TrimSpace(domain))
	if _, err := model.Query[Domain]().WhereEq("domain", domain).Delete(ctx); err != nil {
		return err
	}

	return forget(ctx, "domain:"+domain)
}

// reserved reports whether a domain belongs to the central application: a
// central domain, or a reserved subdomain, alone or of a central domain.
func reserved(ctx context.Context, domain string) bool {
	cfg := from(ctx).cfg
	label := domain
	if sub, ok := subdomain(ctx, domain); ok {
		label = sub
	}

	return isCentral(ctx, domain) || slices.Contains(cfg.ReservedSubdomains, label)
}

// checkID fails for a tenant ID that can't name a directory or a cache key:
// IDs are letters, digits, - and _.
func checkID(id string) error {
	if !namePattern.MatchString(id) {
		return fmt.Errorf("tenancy: %q can't be a tenant's ID: use up to 63 letters, digits, - and _", id)
	}

	return nil
}

// uniqueIgnoringCase fails when another tenant's ID differs from id only in
// case, since their directories would be one on macOS and Windows.
func uniqueIgnoringCase(ctx context.Context, id string) error {
	other, err := model.Query[Tenant]().WhereRaw("lower(id) = ? and id <> ?", strings.ToLower(id), id).First(ctx)
	if db.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}

	return fmt.Errorf("tenancy: the tenant %q exists, and IDs that differ only in case would share files", other.ID)
}

var domainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// Save stores the tenant's changed Data.
func Save(ctx context.Context, tenant *Tenant) error {
	ctx = Central(ctx)
	if err := model.Save(ctx, tenant); err != nil {
		return err
	}

	return forgetTenant(ctx, tenant)
}

// Create stores a new tenant with its domains. Then, unless Config says
// otherwise, it creates the tenant's database and runs the tenant
// migrations, and the seeders when SeedOnCreate is set. When one of these
// steps fails, Create deletes what it created and returns the error.
func Create(ctx context.Context, tenant *Tenant, domains ...string) error {
	ctx = Central(ctx)
	t := from(ctx)

	err := db.Transaction(ctx, func(ctx context.Context) error {
		if err := model.Create(ctx, tenant); err != nil {
			return err
		}
		// The ID is known now. An ID or a name that can't be a
		// database's fails before anything is stored, since Delete
		// couldn't undo it.
		if err := checkID(tenant.ID); err != nil {
			return err
		}
		if err := uniqueIgnoringCase(ctx, tenant.ID); err != nil {
			return err
		}
		if t.cfg.Database != Shared {
			if _, err := t.databaseName(tenant); err != nil {
				return err
			}
		}
		for _, domain := range domains {
			if err := AddDomain(ctx, tenant, domain); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	if created, err := t.prepare(ctx, tenant); err != nil {
		// Undo only what Create did: a database that existed isn't the
		// new tenant's to drop.
		var undo error
		if created {
			undo = DeleteDatabase(ctx, tenant)
		}

		return errors.Join(err, undo, removeRows(ctx, tenant))
	}

	return dispatch(ctx, TenantCreated{Tenant: tenant})
}

// prepare creates, migrates and seeds a new tenant's database, as Config
// says. It reports whether it created the database.
func (t *Tenancy) prepare(ctx context.Context, tenant *Tenant) (created bool, err error) {
	if t.cfg.Database == Shared {
		return false, nil
	}
	if t.cfg.CreateDatabase {
		if err := CreateDatabase(ctx, tenant); err != nil {
			return false, err
		}
		created = true
	}
	if t.cfg.MigrateOnCreate {
		if err := Migrate(ctx, tenant); err != nil {
			return created, err
		}
	}
	if t.cfg.SeedOnCreate {
		if err := Seed(ctx, tenant); err != nil {
			return created, err
		}
	}

	return created, nil
}

// Delete deletes the tenant's database, unless Database is Shared, and its
// row and domains.
func Delete(ctx context.Context, tenant *Tenant) error {
	ctx = Central(ctx)
	t := from(ctx)

	if t.cfg.Database != Shared && t.cfg.CreateDatabase {
		if err := DeleteDatabase(ctx, tenant); err != nil {
			return err
		}
	}

	if err := removeRows(ctx, tenant); err != nil {
		return err
	}

	return dispatch(ctx, TenantDeleted{Tenant: tenant})
}

// removeRows deletes the tenant's row and domains, and forgets them in the
// resolver cache.
func removeRows(ctx context.Context, tenant *Tenant) error {
	domains, err := Domains(ctx, tenant)
	if err != nil {
		return err
	}
	if _, err := model.Query[Domain]().WhereEq("tenant_id", tenant.ID).Delete(ctx); err != nil {
		return err
	}
	if _, err := model.Query[Tenant]().WhereEq("id", tenant.ID).Delete(ctx); err != nil {
		return err
	}

	for _, domain := range domains {
		if err := forget(ctx, "domain:"+domain.Domain); err != nil {
			return err
		}
	}

	return forgetTenant(ctx, tenant)
}
