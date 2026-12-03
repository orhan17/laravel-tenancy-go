package tenancy

import (
	"context"
	"fmt"

	"go.laravel.com/model"
	"go.laravel.com/web"
)

// TenantColumn is the column that holds a row's tenant in single-database
// tenancy.
const TenantColumn = "tenant_id"

// Scope is a query scope that keeps the rows of the tenant that ctx runs for,
// for models that share the central database and hold their tenant in a
// tenant_id column. In the central context it keeps no rows, so a query
// that forgot to initialize tenancy can't read every tenant's rows.
//
//	posts, err := model.Query[models.Post]().Scope(tenancy.Scope[models.Post](r)).Get(r)
func Scope[T any](ctx context.Context) func(*model.Builder[T]) *model.Builder[T] {
	tenant := Current(ctx)

	return func(q *model.Builder[T]) *model.Builder[T] {
		if tenant == nil {
			return q.WhereRaw("1 = 0")
		}

		return q.WhereEq(TenantColumn, tenant.ID)
	}
}

// Query returns a query of the model's rows that belong to the tenant that
// ctx runs for: model.Query with Scope.
func Query[T any](ctx context.Context) *model.Builder[T] {
	return model.Query[T]().Scope(Scope[T](ctx))
}

// FromRoute returns the row of the request's tenant that the route
// parameter names, as model.FromRoute does for every tenant's rows. Another
// tenant's row answers 404. For a key from elsewhere, use
// Query[T](ctx).Find(ctx, key) rather than model.Find:
//
//	post, err := tenancy.FromRoute[models.Post](r, "post")
func FromRoute[T any](r *web.Request, param string) (T, error) {
	return Query[T](r).FromRoute(r, param)
}

// Fill sets a new row's tenant to the tenant that ctx runs for, unless it's
// set. Call it from the model's Creating hook:
//
//	func (p *Post) Creating(ctx context.Context) error {
//		return tenancy.Fill(ctx, &p.TenantID)
//	}
//
// In the central context, a row without a tenant fails with ErrNoTenant. In
// a tenant's context, a row of another tenant fails with an
// *OtherTenantError.
func Fill(ctx context.Context, tenantID *string) error {
	tenant := Current(ctx)
	if *tenantID != "" {
		return Guard(ctx, *tenantID)
	}
	if tenant == nil {
		return ErrNoTenant
	}
	*tenantID = tenant.ID

	return nil
}

// Guard fails with an *OtherTenantError when ctx runs for a tenant and the
// row belongs to another one. Call it from the model's Updating and
// Deleting hooks, so a row read without Scope can't be changed by another
// tenant:
//
//	func (p *Post) Updating(ctx context.Context) error {
//		return tenancy.Guard(ctx, p.TenantID)
//	}
//
// The central context may change any tenant's rows.
func Guard(ctx context.Context, tenantID string) error {
	tenant := Current(ctx)
	if tenant != nil && tenant.ID != tenantID {
		return &OtherTenantError{Tenant: tenant.ID, Row: tenantID}
	}

	return nil
}

// OtherTenantError is the error of writing a row of another tenant than
// the one the context runs for.
type OtherTenantError struct {
	Tenant, Row string
}

func (e *OtherTenantError) Error() string {
	return fmt.Sprintf("tenancy: tenant %s can't write a row of tenant %s", e.Tenant, e.Row)
}
