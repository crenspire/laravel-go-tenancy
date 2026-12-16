package tenancy_test

import (
	"context"
	"path/filepath"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"

	"github.com/crenspire/laravel-go-tenancy"
)

// newDatabaseApp builds a test application in database mode, with each
// tenant's SQLite database in a temporary directory.
func newDatabaseApp(t *testing.T) *laraveltest.Client {
	t.Helper()

	dir := t.TempDir()
	ten := tenancy.New(func(cfg *tenancy.Config) {
		cfg.Drivers = []db.Driver{sqlite.Driver}
		cfg.TenantMigrations = []db.Migration{
			{Name: "2026_12_04_000001_create_notes_table", Run: createNotesTable},
		}
	})

	return newApp(t, ten, env(map[string]string{
		"TENANCY_MODE":                  "database",
		"TENANCY_IDENTIFY":              "header",
		"TENANCY_DATABASE_URL_TEMPLATE": "sqlite://" + filepath.ToSlash(filepath.Join(dir, "tenant_{id}.sqlite")),
	}))
}

func notes(t *testing.T, ctx context.Context, tenant tenancy.Tenant) int {
	t.Helper()

	count, err := tenancy.RunValue(ctx, tenant, func(ctx context.Context) (int, error) {
		return db.Table("notes").Count(ctx)
	})
	must(t, err)

	return count
}

func TestEachTenantHasADatabaseOfItsOwn(t *testing.T) {
	client := newDatabaseApp(t)
	ctx := client.Context()

	acme := createTenant(t, ctx, "Acme")
	globex := createTenant(t, ctx, "Globex")

	client.WithHeader("X-Tenant", acme.ID.String()).Get("/notes").AssertOK().AssertJSONPath("notes", 1)
	client.WithHeader("X-Tenant", acme.ID.String()).Get("/notes").AssertOK().AssertJSONPath("notes", 2)
	client.WithHeader("X-Tenant", globex.ID.String()).Get("/notes").AssertOK().AssertJSONPath("notes", 1)

	if got := notes(t, ctx, acme); got != 2 {
		t.Errorf("acme has %d notes, want 2", got)
	}
	if got := notes(t, ctx, globex); got != 1 {
		t.Errorf("globex has %d notes, want 1", got)
	}

	// The tenants table stays on the central database, even as a tenant.
	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		found, err := tenancy.Find(ctx, globex.ID)
		if err == nil && found.Name != "Globex" {
			t.Errorf("got %q, want Globex", found.Name)
		}
		return err
	}))
}

func TestTenantsMigrateMigratesEachTenant(t *testing.T) {
	client := newDatabaseApp(t)
	ctx := client.Context()

	client.Command("tenants:create Acme").AssertSuccessful()
	client.Command("tenants:migrate").
		AssertSuccessful().
		AssertErrorOutputContains("ran 0 migrations")
	client.Command("tenants:migrate --fresh").
		AssertSuccessful().
		AssertErrorOutputContains("ran 1 migrations")

	tenants, err := tenancy.All(ctx)
	must(t, err)
	if len(tenants) != 1 {
		t.Fatalf("got %d tenants, want 1", len(tenants))
	}
	if got := notes(t, ctx, tenants[0]); got != 0 {
		t.Errorf("got %d notes, want 0", got)
	}
}
