package tenancy_test

import (
	"context"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	"github.com/crenspire/laravel-go-tenancy"
)

// Project is a tenant-owned model of the test application, for single mode.
type Project struct {
	ID        int64     `json:"id"`
	TenantID  int64     `json:"tenant_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Creating sets the project's tenant.
func (p *Project) Creating(ctx context.Context) error {
	return tenancy.Fill(ctx, &p.TenantID)
}

// Deleting refuses to delete another tenant's project.
func (p *Project) Deleting(ctx context.Context) error {
	return tenancy.Verify(ctx, p.TenantID)
}

func createProjectsTable(ctx context.Context) error {
	return schema.Create(ctx, "projects", func(table *schema.Blueprint) {
		table.ID()
		tenancy.Column(table)
		table.String("name")
		table.Timestamps()
	})
}

// createNotesTable is a tenant migration, for database mode.
func createNotesTable(ctx context.Context) error {
	return schema.Create(ctx, "notes", func(table *schema.Blueprint) {
		table.ID()
		table.String("body")
		table.Timestamps()
	})
}

// whoami answers with the current tenant's name, or central.
func whoami(r *web.Request) *web.Response {
	if tenant, ok := tenancy.Current(r); ok {
		return web.Text(tenant.Name)
	}

	return web.Text("central")
}

// countNotes adds a note to the current database and answers with how many
// notes it holds.
func countNotes(r *web.Request) *web.Response {
	now := time.Now()
	if err := db.Table("notes").Insert(r, db.Values{"body": "hi", "created_at": now, "updated_at": now}); err != nil {
		return web.Fail(err)
	}
	count, err := db.Table("notes").Count(r)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]int{"notes": count})
}

// newApp builds a test application with ten installed, or tenancy.New()
// when ten is nil.
func newApp(t testing.TB, ten *tenancy.Tenancy, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	if ten == nil {
		ten = tenancy.New()
	}
	t.Cleanup(func() { _ = ten.Close() })

	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{ten},
		Migrations: []db.Migration{
			{Name: "2026_12_04_000001_create_projects_table", Run: createProjectsTable},
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/whoami", whoami).Middleware(tenancy.Identify{})
				route.Get("/optional", whoami).Middleware(tenancy.Identify{Optional: true})
				route.Get("/t/{tenant}/whoami", whoami).Middleware(tenancy.Identify{})
				route.Get("/notes", countNotes).Middleware(tenancy.Identify{})
			},
		},
	}, with...)
}

// env returns an option that sets environment variables.
func env(vars map[string]string) laraveltest.Option {
	return laraveltest.Env(vars)
}

func createTenant(t testing.TB, ctx context.Context, name string, domains ...string) tenancy.Tenant {
	t.Helper()

	tenant, err := tenancy.Create(ctx, tenancy.Tenant{Name: name, Domains: domains})
	if err != nil {
		t.Fatal(err)
	}

	return tenant
}

func must(t testing.TB, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}
