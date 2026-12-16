package tenancy

import (
	"context"
	"encoding"
	"fmt"
	"net/http"
	"reflect"
	"strconv"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"

	"github.com/crenspire/laravel-go-tenancy/migrations"
)

// Scoped starts a query of M limited to the rows of ctx's tenant, by the
// tenant column (Config.Column, tenant_id by default), for single mode:
//
//	projects, err := tenancy.Scoped[models.Project](r).Latest("created_at").Get(r)
//
// When ctx runs as no tenant, the query matches no rows, so a route that
// forgot the Identify middleware can't read every tenant's rows. Laravel Go
// has no global scopes, so use Scoped (or [Scope]) wherever you query a
// tenant-owned model.
func Scoped[M any](ctx context.Context) *model.Builder[M] {
	return model.Query[M]().Scope(Scope[M](ctx))
}

// Scope returns a scope that limits a query of M to ctx's tenant, as
// [Scoped] does, for queries you start yourself:
//
//	posts, err := model.Query[models.Post]().Scope(tenancy.Scope[models.Post](r)).Get(r)
func Scope[M any](ctx context.Context) func(q *model.Builder[M]) *model.Builder[M] {
	column := From(ctx).cfg.Column
	id, ok := ID(ctx)

	return func(q *model.Builder[M]) *model.Builder[M] {
		if !ok {
			return q.WhereRaw("1 = 0")
		}

		return q.WhereEq(column, id.Raw())
	}
}

// Where returns a scope for the query builder that limits a db.Table query
// to ctx's tenant, as [Scope] does for models:
//
//	count, err := db.Table("projects").Scope(tenancy.Where(r)).Count(r)
func Where(ctx context.Context) func(q *db.Query) *db.Query {
	column := From(ctx).cfg.Column
	id, ok := ID(ctx)

	return func(q *db.Query) *db.Query {
		if !ok {
			return q.WhereRaw("1 = 0")
		}

		return q.WhereEq(column, id.Raw())
	}
}

// WrongTenantError is a write to a row of another tenant than the current
// one. It answers with a 404, so it doesn't reveal that the row exists.
type WrongTenantError struct {
	// Row and Current are the keys of the row's tenant and the current one.
	Row, Current string
}

func (e *WrongTenantError) Error() string {
	return fmt.Sprintf("tenancy: the row belongs to tenant %s, not to the current tenant %s", e.Row, e.Current)
}

// StatusCode returns 404.
func (*WrongTenantError) StatusCode() int { return http.StatusNotFound }

// Fill sets field, a model's tenant column, to ctx's tenant when it is
// zero, and returns a [*WrongTenantError] when it holds another tenant. It
// does nothing when ctx runs as no tenant. Laravel Go's model hooks are
// methods on each model, so call Fill from the Creating hook of every
// tenant-owned model:
//
//	func (p *Project) Creating(ctx context.Context) error {
//		return tenancy.Fill(ctx, &p.TenantID)
//	}
//
// field may be an int64, an int, a string, a pointer to an int64 or a string
// (for a nullable column), a [Key], or a type with an UnmarshalText method,
// such as uuid.UUID.
func Fill[K any](ctx context.Context, field *K) error {
	id, ok := ID(ctx)
	if !ok {
		return nil
	}
	if v := reflect.ValueOf(any(*field)); v.IsValid() && !v.IsZero() {
		if v.Kind() == reflect.Pointer {
			return Verify(ctx, v.Elem().Interface())
		}
		return Verify(ctx, *field)
	}

	switch f := any(field).(type) {
	case *Key:
		*f = id
	case *int64:
		n, err := intKey(id)
		*f = n
		return err
	case *int:
		n, err := intKey(id)
		*f = int(n)
		return err
	case **int64:
		n, err := intKey(id)
		*f = &n
		return err
	case *string:
		*f = id.String()
	case **string:
		s := id.String()
		*f = &s
	case encoding.TextUnmarshaler:
		return f.UnmarshalText([]byte(id.String()))
	default:
		return fmt.Errorf("tenancy: Fill can't set a %T to a tenant key", *field)
	}

	return nil
}

func intKey(id Key) (int64, error) {
	if n, ok := id.Int64(); ok {
		return n, nil
	}

	return strconv.ParseInt(id.String(), 10, 64)
}

// Verify returns a [*WrongTenantError] when ctx runs as a tenant and value,
// a row's tenant key, is another tenant's. Call it from the Updating and
// Deleting hooks of tenant-owned models:
//
//	func (p *Project) Deleting(ctx context.Context) error {
//		return tenancy.Verify(ctx, p.TenantID)
//	}
func Verify(ctx context.Context, value any) error {
	id, ok := ID(ctx)
	if !ok {
		return nil
	}
	row := fmt.Sprint(value)
	if k, isKey := value.(Key); isKey {
		row = k.String()
	}
	if row != id.String() {
		return &WrongTenantError{Row: row, Current: id.String()}
	}

	return nil
}

// Column adds the tenant column (tenant_id) and its index to a tenant-owned
// table in a migration, for single mode. keyType is the tenants table's key
// type, "int" unless you give TENANCY_KEY_TYPE's value:
//
//	return schema.Create(ctx, "projects", func(table *schema.Blueprint) {
//		table.ID()
//		tenancy.Column(table)
//		table.String("name")
//		table.Timestamps()
//	})
//
// Add a foreign key yourself when you want one:
// table.Foreign("tenant_id").References("tenants", "id").CascadeOnDelete().
func Column(table *schema.Blueprint, keyType ...string) *db.Column {
	kind := IntKey
	if len(keyType) > 0 && keyType[0] != "" {
		kind = keyType[0]
	}

	return migrations.TenantColumn(table, "tenant_id", kind).Index()
}
