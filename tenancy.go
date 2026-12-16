// Package tenancy makes a Laravel Go application multi-tenant, in the spirit of
// stancl/tenancy and spatie/laravel-multitenancy.
//
// It identifies the tenant of each request (by domain, subdomain, header,
// path, or a resolver of your own), carries the tenant on the context, and
// isolates each tenant's data in one of two modes:
//
//   - single: every tenant shares one database, and tenant-owned tables have
//     a tenant_id column that [Scoped] filters on and [Fill] sets.
//   - database: every tenant has a database of its own, opened from a URL
//     template, and the tenant's requests, commands, and jobs run their
//     queries on it.
//
// Install it in bootstrap/app.go:
//
//	Packages: []laravel.Package{tenancy.New()},
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"github.com/crenspire/laravel-go-tenancy/migrations"
)

// Isolation modes that Config.Mode (TENANCY_MODE) accepts.
const (
	// SingleDatabase keeps every tenant's rows in the application's database,
	// told apart by a tenant_id column.
	SingleDatabase = "single"
	// DatabasePerTenant keeps every tenant's rows in a database of its own.
	DatabasePerTenant = "database"
)

// Identifiers that Config.Identify (TENANCY_IDENTIFY) accepts.
const (
	// ByDomain looks the request's full host name up in tenant_domains.
	ByDomain = "domain"
	// BySubdomain looks the label before one of Config.CentralDomains up in
	// tenant_domains, so acme.example.com finds the tenant whose domain is
	// acme.
	BySubdomain = "subdomain"
	// ByHeader reads the tenant's key from Config.Header.
	ByHeader = "header"
	// ByPath reads the tenant's key from the route parameter
	// Config.PathParameter, or from the path's first segment in global
	// middleware, which runs before routing.
	ByPath = "path"
	// ByResolver asks Config.Resolver.
	ByResolver = "resolver"
)

// CacheStoreName is the name of the cache store that prefixes every key with
// the current tenant's. Select it with CACHE_STORE=tenancy.
const CacheStoreName = "tenancy"

// Config is the package's settings. Register reads them from the
// environment, then applies the functions passed to [New].
type Config struct {
	// Mode is SingleDatabase or DatabasePerTenant. TENANCY_MODE sets it,
	// and it defaults to single.
	Mode string
	// KeyType is the type of the tenants table's key: "int" (a big
	// integer, the default), "uuid", or "string". TENANCY_KEY_TYPE sets it.
	KeyType string
	// Column names the tenant column of tenant-owned tables in single mode.
	// TENANCY_COLUMN sets it, and it defaults to tenant_id.
	Column string

	// Identify lists how the Identify middleware finds a request's tenant,
	// tried in order: domain, subdomain, header, path, or resolver.
	// TENANCY_IDENTIFY sets it as a comma-separated list, and it defaults to
	// domain (or resolver when only Resolver is set).
	Identify []string
	// CentralDomains are the application's own hosts, such as example.com,
	// which serve central pages rather than a tenant's.
	// TENANCY_CENTRAL_DOMAINS sets them, separated by commas.
	CentralDomains []string
	// Header names the header that carries the tenant's key for the header
	// identifier. TENANCY_HEADER sets it, and it defaults to X-Tenant.
	Header string
	// PathParameter names the route parameter that carries the tenant's key
	// for the path identifier. TENANCY_PATH_PARAMETER sets it, and it
	// defaults to tenant.
	PathParameter string
	// Resolver finds the tenant of a request for the resolver identifier.
	// It returns nil and no error when the request names no tenant.
	Resolver Resolver
	// NotFoundStatus is the status the Identify middleware answers with when
	// a request names a tenant that doesn't exist, or names none on a host
	// that isn't central. Zero lets such requests through in the central
	// context instead. TENANCY_NOT_FOUND_STATUS sets it, and it defaults to
	// 404.
	NotFoundStatus int
	// Middleware adds the Identify middleware to the application's
	// middleware: "global", "web", "api", or "web,api". Empty (the default)
	// adds it nowhere, so you attach tenancy.Identify{} to your tenant
	// routes. TENANCY_MIDDLEWARE sets it.
	Middleware []string

	// DatabaseURLTemplate is each tenant's database URL in database mode,
	// with {id} standing for the tenant's key, such as
	// postgres://app:secret@db/tenant_{id}. TENANCY_DATABASE_URL_TEMPLATE
	// sets it.
	DatabaseURLTemplate string
	// DatabaseURL, when set, returns a tenant's database URL in place of
	// DatabaseURLTemplate, such as one stored in the tenant's data.
	DatabaseURL func(tenant Tenant) string
	// DatabaseMaxConnections limits each tenant database's pool.
	// TENANCY_DATABASE_MAX_CONNECTIONS sets it, and it defaults to 5.
	DatabaseMaxConnections int
	// CreateDatabase creates a new tenant's PostgreSQL, MySQL, or MariaDB
	// database when the tenant is created in database mode. SQLite creates
	// its file by itself. TENANCY_CREATE_DATABASE sets it, and it defaults to
	// true.
	CreateDatabase bool
	// MigrateOnCreate runs TenantMigrations on a new tenant's database when
	// the tenant is created in database mode. TENANCY_MIGRATE_ON_CREATE sets
	// it, and it defaults to true.
	MigrateOnCreate bool
	// TenantMigrations are the migrations of each tenant's database in
	// database mode, which tenants:migrate runs. The application's own
	// migrations run on the central database.
	TenantMigrations []db.Migration
	// Drivers are the database drivers that open tenant databases in
	// database mode, usually the same as laravel.Options.Drivers, which
	// packages can't read.
	Drivers []db.Driver

	// TenantCommands are the commands that tenants:run may run for each
	// tenant.
	TenantCommands []laravel.Command

	// CacheStore names the store that the tenancy cache store keeps its
	// values in. TENANCY_CACHE_STORE sets it, and it defaults to
	// CACHE_STORE, or memory when CACHE_STORE is tenancy.
	CacheStore string
	// CachePrefix prefixes the tenancy cache store's keys and [CacheKey]'s,
	// with {id} standing for the tenant's key. TENANCY_CACHE_PREFIX sets it,
	// and it defaults to tenant_{id}:.
	CachePrefix string
	// StoragePrefix prefixes the paths that [Path] returns, with {id}
	// standing for the tenant's key. TENANCY_STORAGE_PREFIX sets it, and it
	// defaults to tenants/{id}.
	StoragePrefix string
}

// Resolver finds the tenant of a request, for the resolver identifier. It
// returns nil and no error when the request names no tenant. Look tenants up
// with [Find] or [FindByDomain], which read the central database.
type Resolver func(r *web.Request) (*Tenant, error)

// Tenancy is the package and its service. Install it with
// laravel.Options.Packages, and reach it from a context with [From].
type Tenancy struct {
	configure []func(cfg *Config)
	cfg       Config

	mu    sync.Mutex
	pools map[Key]*db.DB
}

// New returns the package. Each configure function changes the settings
// that Register read from the environment.
func New(configure ...func(cfg *Config)) *Tenancy {
	return &Tenancy{configure: configure}
}

// From returns the Tenancy that ctx's application installed. It panics if the
// application didn't install the package.
func From(ctx context.Context) *Tenancy {
	return laravel.ServicesOf[*Tenancy](ctx)
}

// Config returns the package's settings.
func (t *Tenancy) Config() Config {
	return t.cfg
}

// Register installs the package in an application.
func (t *Tenancy) Register(app *laravel.Registrar) error {
	cfg, err := t.read(app.Env(), app.Config())
	if err != nil {
		return err
	}
	t.cfg = cfg
	t.mu.Lock()
	if t.pools == nil {
		t.pools = map[Key]*db.DB{}
	}
	t.mu.Unlock()

	app.Services(t)
	app.Migrations(migrations.For(cfg.KeyType)...)
	app.CacheStore(CacheStoreName, &cacheStore{tenancy: t})
	app.Commands(
		&listCommand{},
		&createCommand{},
		&migrateCommand{},
		&runCommand{},
	)
	if len(cfg.Middleware) > 0 {
		app.Middleware(func(m *laravel.Middleware) {
			for _, where := range cfg.Middleware {
				switch where {
				case "global":
					m.Global.Append(Identify{})
				case "web":
					m.Web.Append(Identify{})
				case "api":
					m.API.Append(Identify{})
				}
			}
		})
	}

	return nil
}

// read returns the settings from env and the configure functions, and
// checks them.
func (t *Tenancy) read(env *config.Env, app *config.Config) (Config, error) {
	cfg := Config{
		Mode:                   env.String("TENANCY_MODE", SingleDatabase),
		KeyType:                env.String("TENANCY_KEY_TYPE", IntKey),
		Column:                 env.String("TENANCY_COLUMN", "tenant_id"),
		Identify:               env.List("TENANCY_IDENTIFY"),
		CentralDomains:         env.List("TENANCY_CENTRAL_DOMAINS"),
		Header:                 env.String("TENANCY_HEADER", "X-Tenant"),
		PathParameter:          env.String("TENANCY_PATH_PARAMETER", "tenant"),
		NotFoundStatus:         env.Int("TENANCY_NOT_FOUND_STATUS", 404),
		Middleware:             env.List("TENANCY_MIDDLEWARE"),
		DatabaseURLTemplate:    env.String("TENANCY_DATABASE_URL_TEMPLATE", ""),
		DatabaseMaxConnections: env.Int("TENANCY_DATABASE_MAX_CONNECTIONS", 5),
		CreateDatabase:         env.Bool("TENANCY_CREATE_DATABASE", true),
		MigrateOnCreate:        env.Bool("TENANCY_MIGRATE_ON_CREATE", true),
		CacheStore:             env.String("TENANCY_CACHE_STORE", ""),
		CachePrefix:            env.String("TENANCY_CACHE_PREFIX", "tenant_{id}:"),
		StoragePrefix:          env.String("TENANCY_STORAGE_PREFIX", "tenants/{id}"),
	}
	for _, change := range t.configure {
		change(&cfg)
	}

	// Copies, so a configure function's slices aren't shared or appended to
	// by a later Register.
	cfg.Identify = slices.Clone(cfg.Identify)
	cfg.CentralDomains = slices.Clone(cfg.CentralDomains)
	cfg.Middleware = slices.Clone(cfg.Middleware)
	for i, domain := range cfg.CentralDomains {
		cfg.CentralDomains[i] = strings.ToLower(strings.TrimSpace(domain))
	}
	if len(cfg.Identify) == 0 {
		cfg.Identify = []string{ByDomain}
		if cfg.Resolver != nil {
			cfg.Identify = []string{ByResolver}
		}
	}
	if cfg.CacheStore == "" {
		cfg.CacheStore = app.Cache.Store
		if cfg.CacheStore == "" || cfg.CacheStore == CacheStoreName {
			cfg.CacheStore = "memory"
		}
	}

	return cfg, check(cfg)
}

// check returns an error naming each setting that can't work.
func check(cfg Config) error {
	var errs []error
	switch cfg.Mode {
	case SingleDatabase:
	case DatabasePerTenant:
		if cfg.DatabaseURL == nil && !strings.Contains(cfg.DatabaseURLTemplate, "{id}") {
			errs = append(errs, errors.New("database mode needs TENANCY_DATABASE_URL_TEMPLATE with {id} in it, such as postgres://app@db/tenant_{id}"))
		}
		if len(cfg.Drivers) == 0 {
			errs = append(errs, errors.New("database mode needs the database drivers in Config.Drivers, such as tenancy.New(func(cfg *tenancy.Config) { cfg.Drivers = []db.Driver{postgres.Driver} })"))
		}
	default:
		errs = append(errs, fmt.Errorf("TENANCY_MODE is %q: use single or database", cfg.Mode))
	}
	switch cfg.KeyType {
	case IntKey, UUIDKey, StringKey:
	default:
		errs = append(errs, fmt.Errorf("TENANCY_KEY_TYPE is %q: use int, uuid, or string", cfg.KeyType))
	}
	if cfg.Column == "" {
		errs = append(errs, errors.New("TENANCY_COLUMN is empty"))
	}
	for _, by := range cfg.Identify {
		switch by {
		case ByDomain, BySubdomain, ByHeader, ByPath:
		case ByResolver:
			if cfg.Resolver == nil {
				errs = append(errs, errors.New("TENANCY_IDENTIFY lists resolver, but Config.Resolver is nil"))
			}
		default:
			errs = append(errs, fmt.Errorf("TENANCY_IDENTIFY lists %q: use domain, subdomain, header, path, or resolver", by))
		}
	}
	if slices.Contains(cfg.Identify, BySubdomain) && len(cfg.CentralDomains) == 0 {
		errs = append(errs, errors.New("the subdomain identifier needs TENANCY_CENTRAL_DOMAINS, such as example.com"))
	}
	if slices.Contains(cfg.Identify, ByHeader) && cfg.Header == "" {
		errs = append(errs, errors.New("the header identifier needs TENANCY_HEADER"))
	}
	if slices.Contains(cfg.Identify, ByPath) && cfg.PathParameter == "" {
		errs = append(errs, errors.New("the path identifier needs TENANCY_PATH_PARAMETER"))
	}
	if cfg.NotFoundStatus != 0 && (cfg.NotFoundStatus < 400 || cfg.NotFoundStatus > 599) {
		errs = append(errs, fmt.Errorf("TENANCY_NOT_FOUND_STATUS is %d: use an error status from 400 to 599, or 0 to continue without a tenant", cfg.NotFoundStatus))
	}
	for _, where := range cfg.Middleware {
		switch where {
		case "global", "web", "api":
		default:
			errs = append(errs, fmt.Errorf("TENANCY_MIDDLEWARE lists %q: use global, web, or api", where))
		}
	}
	if cfg.CacheStore == CacheStoreName {
		errs = append(errs, errors.New("TENANCY_CACHE_STORE can't be tenancy itself: name the store that keeps the values, such as database or redis"))
	}
	if cfg.DatabaseMaxConnections < 0 {
		errs = append(errs, errors.New("TENANCY_DATABASE_MAX_CONNECTIONS can't be negative"))
	}

	return errors.Join(errs...)
}

// Close closes every tenant database pool that database mode opened. Call
// it when the application shuts down, after it stops serving.
func (t *Tenancy) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	var errs []error
	for key, conn := range t.pools {
		errs = append(errs, conn.Close())
		delete(t.pools, key)
	}

	return errors.Join(errs...)
}
