# Tenancy for Laravel Go

<!-- crenspire:header -->
[![Go Reference](https://pkg.go.dev/badge/github.com/crenspire/laravel-go-tenancy.svg)](https://pkg.go.dev/github.com/crenspire/laravel-go-tenancy) ![Laravel Go 0.4](https://img.shields.io/badge/Laravel%20Go-0.4-ff2d20) ![Go 1.27+](https://img.shields.io/badge/go-1.27%2B-00add8) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Also available for Laravel Rust: [crenspire/laravel-rust-tenancy](https://github.com/crenspire/laravel-rust-tenancy).

<!-- crenspire:docs -->
**Documentation:** [crenspire.github.io/laravel-go-tenancy](https://crenspire.github.io/laravel-go-tenancy/)

- [Introduction](#introduction)
- [Installation](#installation)
- [Configuration](#configuration)
- [What each mode isolates](#what-each-mode-isolates)
- [Identifying tenants](#identifying-tenants)
- [Creating and finding tenants](#creating-and-finding-tenants)
- [Running code as a tenant](#running-code-as-a-tenant)
- [Single database mode](#single-database-mode)
- [Database per tenant mode](#database-per-tenant-mode)
- [Cache and storage](#cache-and-storage)
- [Queued jobs and listeners](#queued-jobs-and-listeners)
- [Commands](#commands)
- [Testing](#testing)
- [Known limitations](#known-limitations)

<a name="introduction"></a>
## Introduction

`tenancy` makes a [Laravel Go](https://go.laravel.com) application multi-tenant, in the spirit of [stancl/tenancy](https://tenancyforlaravel.com) and [spatie/laravel-multitenancy](https://github.com/spatie/laravel-multitenancy). It identifies each request's tenant, carries the tenant on the context into your handlers, commands, and queued jobs, and keeps tenants' data apart in one of two modes:

- **single**: every tenant shares the application's database, and tenant-owned tables have a `tenant_id` column.
- **database**: every tenant has a database of its own, and a tenant's queries run on it.

> [!NOTE]
> This package targets Laravel Go 0.x, which is in beta. A framework release may break it.

<a name="installation"></a>
## Installation

```shell
go get github.com/crenspire/laravel-go-tenancy
go mod tidy
```

List the package in `bootstrap/app.go`, then run `laravel migrate` to create the `tenants` and `tenant_domains` tables:

```go
import "github.com/crenspire/laravel-go-tenancy"

func Options() laravel.Options {
	return laravel.Options{
		// ...
		Packages: []laravel.Package{tenancy.New()},
	}
}
```

<a name="configuration"></a>
## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `TENANCY_MODE` | `single` | `single` or `database` |
| `TENANCY_KEY_TYPE` | `int` | Key of the `tenants` table: `int`, `uuid`, or `string` |
| `TENANCY_COLUMN` | `tenant_id` | Tenant column of tenant-owned tables (single mode) |
| `TENANCY_IDENTIFY` | `domain` | Identifiers to try, in order: `domain`, `subdomain`, `header`, `path`, `resolver` |
| `TENANCY_CENTRAL_DOMAINS` | | The application's own hosts, comma-separated, such as `example.com` |
| `TENANCY_HEADER` | `X-Tenant` | Header carrying the tenant's key |
| `TENANCY_PATH_PARAMETER` | `tenant` | Route parameter carrying the tenant's key |
| `TENANCY_NOT_FOUND_STATUS` | `404` | Status for an unknown tenant; `0` continues as no tenant |
| `TENANCY_MIDDLEWARE` | | Add `Identify` to `global`, `web`, and/or `api` (comma-separated) |
| `TENANCY_DATABASE_URL_TEMPLATE` | | Tenant database URL with `{id}`, such as `postgres://app:secret@db/tenant_{id}` |
| `TENANCY_DATABASE_MAX_CONNECTIONS` | `5` | Pool size of each tenant database |
| `TENANCY_CREATE_DATABASE` | `true` | Create a new tenant's database (PostgreSQL, MySQL, MariaDB) |
| `TENANCY_MIGRATE_ON_CREATE` | `true` | Run the tenant migrations on a new tenant's database |
| `TENANCY_CACHE_STORE` | `CACHE_STORE`, or `memory` | Store the `tenancy` cache store keeps its values in |
| `TENANCY_CACHE_PREFIX` | `tenant_{id}:` | Prefix of tenant cache keys |
| `TENANCY_STORAGE_PREFIX` | `tenants/{id}` | Directory of tenant files, for `tenancy.Path` |

Settings that can't come from the environment go in `New`'s configure functions:

```go
tenancy.New(func(cfg *tenancy.Config) {
	cfg.Drivers = []db.Driver{postgres.Driver}           // database mode
	cfg.TenantMigrations = tenantmigrations.All           // database mode
	cfg.TenantCommands = []laravel.Command{&commands.SendReports{}}
	cfg.Resolver = func(r *web.Request) (*tenancy.Tenant, error) { /* ... */ }
	cfg.DatabaseURL = func(t tenancy.Tenant) string { /* overrides the template */ }
})
```

An invalid setting (an unknown mode, database mode without a URL template or drivers, an unknown identifier) stops the application at startup with an error that names it.

<a name="what-each-mode-isolates"></a>
## What each mode isolates

| | single | database |
| --- | --- | --- |
| Tenant identification, `tenancy.Current` | Yes | Yes |
| Queries through `db.*`, the query builder, models, `db.Transaction` | Only through `tenancy.Scoped` / `Scope` / `Where` (no global scopes in Laravel Go) | **Yes, automatically**: the request's context is bound to the tenant's database |
| New rows get `tenant_id` | Via `tenancy.Fill` in each model's `Creating` hook | Not needed |
| Writes to another tenant's row refused | Via `tenancy.Verify` in `Updating` / `Deleting` hooks | Not possible: other tenants' rows aren't in the database |
| Validation rules `Unique` / `Exists`, `model.FromRoute` | No (they don't know about `tenant_id`) | Yes |
| Signed-in user | Shared `users` table | Read from the tenant's database when `Identify` runs before `auth.Session` |
| Migrations | `migrate` (one schema for all) | `migrate` for central tables, `tenants:migrate` for tenant tables |
| Cache | With `CACHE_STORE=tenancy`, or `tenancy.CacheKey` | Same |
| Storage | `tenancy.Path` | Same |
| Log lines | Carry `tenant=<key>` | Same |
| Queued jobs | Carry the tenant; `tenancy.JobMiddleware` restores it | Same, including the database |
| Sessions | Shared store, keyed by cookie | Same (the session store keeps its own connection) |
| Queue, cache, and session database tables | Central | Central (those stores keep their own connection) |
| `queue:"model"` job fields | Work | Read from the **central** database: store IDs instead |

<a name="identifying-tenants"></a>
## Identifying tenants

The `tenancy.Identify` middleware finds the tenant of a request and runs the rest of the request as that tenant. Attach it to your tenant routes:

```go
func Web(route *routing.Router, cfg *config.Config) {
	route.Get("/", home.Show) // central

	route.Middleware(tenancy.Identify{}).Group(func(route *routing.Router) {
		route.Get("/dashboard", dashboard.Show)
	})
}
```

Or set `TENANCY_MIDDLEWARE=global` (or `web`, `api`) to add it everywhere. Requests to a host in `TENANCY_CENTRAL_DOMAINS` that name no tenant then run as no tenant.

The identifiers in `TENANCY_IDENTIFY` are tried in order, and the first that the request carries decides:

| Identifier | Reads | Looks up |
| --- | --- | --- |
| `domain` | The full host, such as `acme.com` | `tenant_domains.domain` |
| `subdomain` | The label before a central domain, such as `acme` in `acme.example.com` | `tenant_domains.domain` |
| `header` | `X-Tenant: 42` | `tenants.id` |
| `path` | The `{tenant}` route parameter, or the first path segment in global middleware | `tenants.id` |
| `resolver` | Whatever `Config.Resolver` reads | Whatever it returns |

A request that names a tenant that doesn't exist, or names none on a host that isn't central, gets a `404` (`TENANCY_NOT_FOUND_STATUS`). `tenancy.Identify{Optional: true}` lets requests that name no tenant through on every host.

> [!WARNING]
> The `header` and `path` identifiers let any client choose a tenant. Behind them, check that the signed-in user belongs to the tenant.

<a name="creating-and-finding-tenants"></a>
## Creating and finding tenants

```go
tenant, err := tenancy.Create(ctx, tenancy.Tenant{
	Name:    "Acme",
	Domains: []string{"acme.com", "acme"},
	Data:    &db.JSON[map[string]any]{V: map[string]any{"plan": "pro"}},
})

tenant, err = tenancy.Find(ctx, 42)                   // or a Key, string, or uuid.UUID
tenant, err = tenancy.FindByDomain(ctx, "acme.com")
tenants, err := tenancy.All(ctx)

err = tenancy.AddDomain(ctx, tenant.ID, "acme.org")
err = tenancy.RemoveDomain(ctx, "acme.org")
err = tenancy.Delete(ctx, tenant.ID)
```

`int` keys are assigned by the database, `uuid` keys are generated (version 7), and `string` keys must be given: `tenancy.Tenant{ID: tenancy.StringID("acme")}`. A missing tenant is a `*tenancy.NotFoundError`, which answers with a `404`. These functions always use the central database, even as a tenant.

<a name="running-code-as-a-tenant"></a>
## Running code as a tenant

```go
tenant, ok := tenancy.Current(r) // in a handler behind Identify
id, ok := tenancy.ID(r)

err := tenancy.Run(ctx, tenant, func(ctx context.Context) error {
	return reports.Send(ctx) // runs as tenant, on its database in database mode
})

err = tenancy.Each(ctx, func(ctx context.Context, tenant tenancy.Tenant) error {
	return reports.Send(ctx)
})

err = tenancy.Central(ctx, func(ctx context.Context) error {
	// as no tenant, on the central database
})
```

<a name="single-database-mode"></a>
## Single database mode

Add the tenant column to tenant-owned tables with `tenancy.Column`:

```go
return schema.Create(ctx, "projects", func(table *schema.Blueprint) {
	table.ID()
	tenancy.Column(table) // tenant_id + index; pass "uuid" or "string" for other key types
	table.String("name")
	table.Timestamps()
})
```

Laravel Go's model hooks are methods on each model, and it has no global scopes, so each tenant-owned model opts in:

```go
func (p *Project) Creating(ctx context.Context) error { return tenancy.Fill(ctx, &p.TenantID) }
func (p *Project) Updating(ctx context.Context, _ db.Values) error { return tenancy.Verify(ctx, p.TenantID) }
func (p *Project) Deleting(ctx context.Context) error { return tenancy.Verify(ctx, p.TenantID) }
```

Query through `Scoped`, which matches **no rows** when the context has no tenant:

```go
projects, err := tenancy.Scoped[models.Project](r).Latest("created_at").Get(r)
posts, err := model.Query[models.Post]().Scope(tenancy.Scope[models.Post](r)).Get(r)
count, err := db.Table("projects").Scope(tenancy.Where(r)).Count(r)
```

Bulk writes (`Update`/`Delete` on a query, `model.InsertMany`, `model.Upsert`) skip hooks, so scope them yourself.

<a name="database-per-tenant-mode"></a>
## Database per tenant mode

```ini
TENANCY_MODE=database
TENANCY_DATABASE_URL_TEMPLATE=postgres://app:secret@db.internal/tenant_{id}
TENANCY_MIDDLEWARE=global
```

```go
tenancy.New(func(cfg *tenancy.Config) {
	cfg.Drivers = []db.Driver{postgres.Driver}
	cfg.TenantMigrations = tenantmigrations.All // a separate migrations package
})
```

The `Identify` middleware (and `Run`) opens the tenant's database once with `db.Open`, keeps the pool, and binds the request's context to it with `(*db.DB).Context`, so every `db`, query builder, model, transaction, and validation query in the request runs on the tenant's database. The `tenants` tables stay on the application's (central) database. Tenant pools carry the application's encrypter and morph map. Call `tenancy.From(ctx).Close()` (or keep the `*tenancy.Tenancy` from `New` and close it) on shutdown.

`tenancy.Create` creates the database (PostgreSQL, MySQL, MariaDB; SQLite creates its file) and runs the tenant migrations. `tenants:migrate` runs them on every tenant.

<a name="cache-and-storage"></a>
## Cache and storage

The package registers a cache store named `tenancy` that prefixes every key and lock with the tenant's prefix and keeps the values in `TENANCY_CACHE_STORE`:

```ini
CACHE_STORE=tenancy
TENANCY_CACHE_STORE=redis
```

Flushing it as a tenant returns `tenancy.ErrFlushTenantCache`, because the wrapped store can only flush everything; as no tenant, it flushes the wrapped store. With another store, prefix keys yourself with `tenancy.CacheKey(ctx, "plan")`. `cache.Memo` memoizes by key within a request, so don't switch tenants with `Run` inside a request that reads memoized values.

Laravel Go's storage has no hook for prefixing paths, so pass tenant files through `tenancy.Path`:

```go
err := storage.Put(r, tenancy.Path(r, "invoices/42.pdf"), pdf) // tenants/7/invoices/42.pdf
```

<a name="queued-jobs-and-listeners"></a>
## Queued jobs and listeners

Laravel Go serializes a context's log values, hidden ones included, into every job dispatched from it. As a tenant, the context carries the hidden value `tenancy.tenant`, so a job only needs the middleware that restores it:

```go
func (j SendReport) Middleware() []queue.Middleware {
	return []queue.Middleware{tenancy.JobMiddleware}
}
```

A job whose tenant was deleted is deleted from the queue. Queued listeners have no middleware; start them with `ctx, err := tenancy.Resume(ctx)`.

<a name="commands"></a>
## Commands

| Command | Does |
| --- | --- |
| `tenants:list` | Lists tenants and their domains |
| `tenants:create NAME [DOMAIN...] [--id=KEY]` | Creates a tenant (and its database in database mode) |
| `tenants:migrate [--tenants=1,2] [--fresh]` | Runs `Config.TenantMigrations` on tenant databases (database mode) |
| `tenants:run [--tenants=1,2] -- COMMAND [options] [args]` | Runs a command from `Config.TenantCommands` as each tenant |

`tenants:run` can only run the commands in `Config.TenantCommands`, because packages can't call the application's other commands. Put the command's own options after `--`.

<a name="testing"></a>
## Testing

Your tests run as a tenant with `tenancy.Run(client.Context(), tenant, ...)`, and requests pick their tenant as in production, for example `client.Get("http://acme.test/dashboard")` or `client.WithHeader("X-Tenant", "1").Get(...)`. In database mode, point `TENANCY_DATABASE_URL_TEMPLATE` at `sqlite:///<t.TempDir()>/tenant_{id}.sqlite`; tenant databases are outside `RefreshDatabase`'s transaction.

Run the package's own tests with:

```shell
go mod tidy
go test ./...
```

<a name="known-limitations"></a>
## Known limitations

- No global scopes or global model hooks exist in Laravel Go, so single mode is opt-in per model and per query.
- Packages can't read `laravel.Options.Drivers` or the application's query listener, so database mode needs `Config.Drivers`, and tenant queries skip `Options.QueryListener` and the query log.
- There is no global job middleware, so each tenant-aware job lists `tenancy.JobMiddleware`; `queue:"model"` fields are re-read from the central database.
- Tenant database pools stay open until `Close` or `Delete`; with many tenants, mind `TENANCY_DATABASE_MAX_CONNECTIONS` times the number of active tenants.
- `Delete` doesn't drop a tenant's database.
- Storage paths and non-`tenancy` cache stores are prefixed only through `Path` and `CacheKey`.

## More packages

This package is one of crenspire's community packages for Laravel Go. See them all at [github.com/crenspire](https://github.com/crenspire).

## License

MIT. See [LICENSE](LICENSE).
