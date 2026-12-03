package tenancy

import (
	"context"
	"flag"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/console"
)

// tenantsFlag adds --tenants, the IDs of the tenants a command works on,
// separated by commas, and --force, which skips the question in production.
type tenantsFlag struct {
	ids   string
	force bool
}

func (f *tenantsFlag) define(flags *flag.FlagSet) {
	flags.StringVar(&f.ids, "tenants", "", "The IDs of the tenants, separated by commas; every tenant when empty")
	flags.BoolVar(&f.force, "force", false, "Run in production without asking")
}

// confirm asks before a command changes the tenants' databases in
// production, unless it was given --force, as Laravel's migrate does.
func (f *tenantsFlag) confirm(ctx context.Context, c *console.Console) (bool, error) {
	if f.force || config.From(ctx).App.Env != config.Production {
		return true, nil
	}

	c.Warn("The application is in production.")
	confirmed, err := c.Confirm(ctx, "Are you sure you want to run this command on the tenants' databases?", false)
	if err != nil || !confirmed {
		return false, err
	}

	return true, nil
}

// tenants returns the tenants that --tenants names, or every tenant.
func (f *tenantsFlag) tenants(ctx context.Context) ([]Tenant, error) {
	if f.ids == "" {
		return All(ctx)
	}

	var tenants []Tenant
	for _, id := range split(f.ids) {
		tenant, err := Find(ctx, id)
		if err != nil {
			return nil, err
		}
		tenants = append(tenants, *tenant)
	}

	return tenants, nil
}

// listCommand is tenants:list.
type listCommand struct{}

func (*listCommand) Name() string        { return "tenants:list" }
func (*listCommand) Description() string { return "List the tenants and their domains" }

func (*listCommand) Run(ctx context.Context, c *console.Console) error {
	tenants, err := All(ctx)
	if err != nil {
		return err
	}

	rows := make([][]string, 0, len(tenants))
	for i := range tenants {
		domains, err := Domains(ctx, &tenants[i])
		if err != nil {
			return err
		}
		names := make([]string, len(domains))
		for j, domain := range domains {
			names[j] = domain.Domain
		}
		rows = append(rows, []string{tenants[i].ID, strings.Join(names, ", ")})
	}
	c.Table([]string{"ID", "Domains"}, rows)

	return nil
}

// migrateCommand is tenants:migrate, or tenants:migrate-fresh.
type migrateCommand struct {
	fresh bool
	tenantsFlag
}

func (m *migrateCommand) Name() string {
	if m.fresh {
		return "tenants:migrate-fresh"
	}

	return "tenants:migrate"
}

func (m *migrateCommand) Description() string {
	if m.fresh {
		return "Drop the tenant databases' tables and run the tenant migrations again"
	}

	return "Run the tenant migrations on the tenant databases"
}

func (m *migrateCommand) Flags(flags *flag.FlagSet) { m.define(flags) }

func (m *migrateCommand) Run(ctx context.Context, c *console.Console) error {
	if ok, err := m.confirm(ctx, c); !ok {
		return err
	}
	tenants, err := m.tenants(ctx)
	if err != nil {
		return err
	}

	for i := range tenants {
		tenant := &tenants[i]
		if m.fresh {
			err = MigrateFresh(ctx, tenant)
		} else {
			err = Migrate(ctx, tenant)
		}
		if err != nil {
			return err
		}
		c.Successf("Migrated tenant %s.", tenant.ID)
	}

	return nil
}

// seedCommand is tenants:seed.
type seedCommand struct {
	tenantsFlag
}

func (*seedCommand) Name() string        { return "tenants:seed" }
func (*seedCommand) Description() string { return "Run the tenant seeders on the tenant databases" }

func (s *seedCommand) Flags(flags *flag.FlagSet) { s.define(flags) }

func (s *seedCommand) Run(ctx context.Context, c *console.Console) error {
	if ok, err := s.confirm(ctx, c); !ok {
		return err
	}
	tenants, err := s.tenants(ctx)
	if err != nil {
		return err
	}

	for i := range tenants {
		if err := Seed(ctx, &tenants[i]); err != nil {
			return err
		}
		c.Successf("Seeded tenant %s.", tenants[i].ID)
	}

	return nil
}
