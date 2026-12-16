// Package migrations creates the central tables that store tenants and their
// domains.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All are the package's migrations with integer tenant keys. Register uses
// [For] with the configured key type instead.
var All = For("int")

// For returns the package's migrations, with the tenants table's key created
// as keyType ("int", "uuid", or "string").
func For(keyType string) []db.Migration {
	return []db.Migration{
		{Name: "2026_12_03_000001_create_tenants_table", Run: createTenantsTable(keyType)},
		{Name: "2026_12_03_000002_create_tenant_domains_table", Run: createTenantDomainsTable(keyType)},
	}
}

func createTenantsTable(keyType string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		return schema.Create(ctx, "tenants", func(table *schema.Blueprint) {
			switch keyType {
			case "uuid":
				table.UUID("id").Primary()
			case "string":
				table.String("id").Primary()
			default:
				table.ID()
			}
			table.String("name")
			table.JSON("data").Nullable()
			table.Timestamps()
		})
	}
}

func createTenantDomainsTable(keyType string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		return schema.Create(ctx, "tenant_domains", func(table *schema.Blueprint) {
			table.ID()
			table.String("domain").Unique()
			TenantColumn(table, "tenant_id", keyType).Index()
			table.Foreign("tenant_id").References("tenants", "id").CascadeOnDelete()
			table.Timestamps()
		})
	}
}

// TenantColumn adds a column named name that holds a tenant's key of
// keyType ("int", "uuid", or "string") to table.
func TenantColumn(table *schema.Blueprint, name, keyType string) *db.Column {
	switch keyType {
	case "uuid":
		return table.UUID(name)
	case "string":
		return table.String(name)
	}

	return table.ForeignID(name)
}
