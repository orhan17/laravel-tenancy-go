package tenancy

import (
	"context"

	"go.laravel.com/model"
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

// Fill sets a new row's tenant to the tenant that ctx runs for, unless it's
// set. Call it from the model's Creating hook:
//
//	func (p *Post) Creating(ctx context.Context) error {
//		return tenancy.Fill(ctx, &p.TenantID)
//	}
//
// In the central context, a row without a tenant fails with ErrNoTenant.
func Fill(ctx context.Context, tenantID *string) error {
	if *tenantID != "" {
		return nil
	}

	tenant := Current(ctx)
	if tenant == nil {
		return ErrNoTenant
	}
	*tenantID = tenant.ID

	return nil
}
