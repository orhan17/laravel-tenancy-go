// Package migrations holds the central database's tenancy tables.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All are the central migrations. The package registers them, so
// applications don't list them themselves.
//
// They keep the names and the schema of stancl/tenancy's PHP migrations, so a
// central database that a PHP application already migrated doesn't run them
// twice.
var All = []db.Migration{
	{Name: "2019_09_15_000010_create_tenants_table", Run: createTenantsTable},
	{Name: "2019_09_15_000020_create_domains_table", Run: createDomainsTable},
}

func createTenantsTable(ctx context.Context) error {
	return schema.Create(ctx, "tenants", func(table *schema.Blueprint) {
		table.String("id").Primary()
		table.Timestamps()
		table.JSON("data").Nullable()
	})
}

func createDomainsTable(ctx context.Context) error {
	return schema.Create(ctx, "domains", func(table *schema.Blueprint) {
		table.Increments("id")
		table.String("domain").Length(255).Unique()
		table.String("tenant_id")
		table.Timestamps()
		table.Foreign("tenant_id").References("tenants", "id").CascadeOnUpdate().CascadeOnDelete()
	})
}
