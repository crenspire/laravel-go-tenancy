package tenancy

import (
	"context"
	"errors"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
)

// DatabaseURL returns the database URL of tenant in database mode, from
// Config.DatabaseURL or Config.DatabaseURLTemplate.
func (t *Tenancy) DatabaseURL(tenant Tenant) string {
	if t.cfg.DatabaseURL != nil {
		return t.cfg.DatabaseURL(tenant)
	}

	return strings.ReplaceAll(t.cfg.DatabaseURLTemplate, "{id}", tenant.ID.String())
}

// Connection returns the pool of tenant's database in database mode,
// opening it on first use. The pool stays open for the life of the process,
// or until [Tenancy.Close] or [Delete]. ctx must carry the application.
func (t *Tenancy) Connection(ctx context.Context, tenant Tenant) (*db.DB, error) {
	return t.connection(ctx, tenant)
}

func (t *Tenancy) connection(ctx context.Context, tenant Tenant) (*db.DB, error) {
	if t.cfg.Mode != DatabasePerTenant {
		return nil, errors.New("tenancy: tenants have databases of their own only in database mode (TENANCY_MODE=database)")
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if conn, ok := t.pools[tenant.ID]; ok {
		return conn, nil
	}

	app := config.From(ctx)
	conn, err := db.Open(db.Config{
		URL:            t.DatabaseURL(tenant),
		BasePath:       app.App.BasePath,
		MaxConnections: t.cfg.DatabaseMaxConnections,
		TimePrecision:  app.Database.TimePrecision,
		Name:           "tenant_" + tenant.ID.String(),
	}, t.cfg.Drivers...)
	if err != nil {
		return nil, err
	}
	// Give the tenant's pool what the application's own pools have: the
	// polymorphic type map, and the encrypter for crypt.Encrypted columns.
	if morphs := db.From(central(ctx)).Morphs(); len(morphs) > 0 {
		conn = conn.WithMorphs(morphs...)
	}
	if encrypter, err := crypt.From(ctx); err == nil && encrypter != nil {
		conn = conn.WithEncrypter(encrypter)
	}
	if t.pools == nil {
		t.pools = map[Key]*db.DB{}
	}
	t.pools[tenant.ID] = conn

	return conn, nil
}

// forget closes and drops the pool of the tenant whose key is id.
func (t *Tenancy) forget(id Key) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if conn, ok := t.pools[id]; ok {
		_ = conn.Close()
		delete(t.pools, id)
	}
}

// prepareDatabase creates a new tenant's database and runs the tenant
// migrations on it, as Config.CreateDatabase and Config.MigrateOnCreate
// allow.
func (t *Tenancy) prepareDatabase(ctx context.Context, tenant Tenant) error {
	url := t.DatabaseURL(tenant)
	if t.cfg.CreateDatabase && !strings.HasPrefix(strings.ToLower(url), "sqlite:") {
		if err := db.CreateDatabase(ctx, db.Config{URL: url}, t.cfg.Drivers...); err != nil {
			return err
		}
	}
	if !t.cfg.MigrateOnCreate || len(t.cfg.TenantMigrations) == 0 {
		return nil
	}
	_, err := Migrate(ctx, tenant, false)

	return err
}

// Migrate runs Config.TenantMigrations on tenant's database in database
// mode and returns how many ran. With fresh, it drops every table first.
func Migrate(ctx context.Context, tenant Tenant, fresh bool) (int, error) {
	t := From(ctx)
	conn, err := t.connection(ctx, tenant)
	if err != nil {
		return 0, err
	}
	migrator := db.Migrator{DB: conn, Migrations: t.cfg.TenantMigrations}

	return RunValue(ctx, tenant, func(ctx context.Context) (int, error) {
		if fresh {
			return migrator.Fresh(ctx)
		}

		return migrator.Migrate(ctx)
	})
}
