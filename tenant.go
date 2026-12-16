package tenancy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"uuid"

	"go.laravel.com/date"
	"go.laravel.com/db"
)

// Tenant is a row of the tenants table, with its domains from
// tenant_domains.
type Tenant struct {
	ID        Key                      `json:"id"`
	Name      string                   `json:"name"`
	Data      *db.JSON[map[string]any] `json:"data"`
	CreatedAt time.Time                `json:"created_at"`
	UpdatedAt time.Time                `json:"updated_at"`

	// Domains are the tenant's domains (or subdomain labels), filled by
	// Find, FindByDomain, All, and Create.
	Domains []string `json:"domains" db:"-"`
}

// Get returns the value under key in the tenant's data, and reports whether
// there is one.
func (t Tenant) Get(key string) (any, bool) {
	if t.Data == nil {
		return nil, false
	}
	v, ok := t.Data.V[key]

	return v, ok
}

// NotFoundError is a tenant that doesn't exist. It answers with a 404.
type NotFoundError struct {
	// Identifier is the key or domain that named the tenant.
	Identifier string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("tenancy: there's no tenant %q", e.Identifier)
}

// StatusCode returns 404.
func (*NotFoundError) StatusCode() int { return http.StatusNotFound }

// IsNotFound reports whether err is a [*NotFoundError].
func IsNotFound(err error) bool {
	var notFound *NotFoundError

	return errors.As(err, &notFound)
}

// Find returns the tenant whose key is id: a [Key], an integer, a string, or
// a uuid.UUID. It returns a [*NotFoundError] when there's none. It always
// reads the central database.
func Find(ctx context.Context, id any) (Tenant, error) {
	key, err := keyOf(From(ctx).cfg.KeyType, id)
	if err != nil {
		return Tenant{}, &NotFoundError{Identifier: fmt.Sprint(id)}
	}
	ctx = centralQueries(ctx)
	tenant, err := db.Table("tenants").WhereEq("id", key.Raw()).First[Tenant](ctx)
	if db.IsNotFound(err) {
		return Tenant{}, &NotFoundError{Identifier: key.String()}
	}
	if err != nil {
		return Tenant{}, err
	}

	return tenant, loadDomains(ctx, &tenant)
}

// FindByDomain returns the tenant that owns domain, matched without regard
// to case. It returns a [*NotFoundError] when there's none.
func FindByDomain(ctx context.Context, domain string) (Tenant, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	ids, err := db.Table("tenant_domains").WhereEq("domain", domain).Pluck[Key](centralQueries(ctx), "tenant_id")
	if err != nil {
		return Tenant{}, err
	}
	if len(ids) == 0 {
		return Tenant{}, &NotFoundError{Identifier: domain}
	}

	return Find(ctx, ids[0])
}

// All returns every tenant, in the order of their keys.
func All(ctx context.Context) ([]Tenant, error) {
	ctx = centralQueries(ctx)
	tenants, err := db.Table("tenants").OrderBy("id").Get[Tenant](ctx)
	if err != nil {
		return nil, err
	}
	for i := range tenants {
		if err := loadDomains(ctx, &tenants[i]); err != nil {
			return nil, err
		}
	}

	return tenants, nil
}

// loadDomains fills tenant.Domains.
func loadDomains(ctx context.Context, tenant *Tenant) error {
	domains, err := db.Table("tenant_domains").
		WhereEq("tenant_id", tenant.ID.Raw()).
		OrderBy("domain").
		Pluck[string](ctx, "domain")
	tenant.Domains = domains

	return err
}

// Create inserts tenant and its Domains, and returns it with its key and
// timestamps. An integer key is assigned by the database, a UUID key is
// generated when tenant.ID is zero, and a string key must be given.
//
// In database mode, Create then creates the tenant's database (unless
// Config.CreateDatabase is off, or the database is SQLite, which creates its
// own file) and runs Config.TenantMigrations on it (unless
// Config.MigrateOnCreate is off).
func Create(ctx context.Context, tenant Tenant) (Tenant, error) {
	t := From(ctx)
	ctx = centralQueries(ctx)
	if strings.TrimSpace(tenant.Name) == "" {
		return Tenant{}, errors.New("tenancy: a tenant needs a name")
	}
	now := date.Now(ctx)
	tenant.CreatedAt, tenant.UpdatedAt = now, now
	values := db.Values{"name": tenant.Name, "created_at": now, "updated_at": now}
	if tenant.Data != nil {
		values["data"] = *tenant.Data
	}

	domains := tenant.Domains
	err := db.Transaction(ctx, func(ctx context.Context) error {
		switch t.cfg.KeyType {
		case IntKey:
			if !tenant.ID.IsZero() {
				values["id"] = tenant.ID.Raw()
				if err := db.Table("tenants").Insert(ctx, values); err != nil {
					return err
				}
				break
			}
			id, err := db.Table("tenants").InsertGetID(ctx, values)
			if err != nil {
				return err
			}
			tenant.ID = IntID(id)
		default:
			if tenant.ID.IsZero() {
				if t.cfg.KeyType == StringKey {
					return errors.New("tenancy: a tenant with a string key needs its ID, such as tenancy.StringID(\"acme\")")
				}
				tenant.ID = StringID(uuid.NewV7().String())
			}
			values["id"] = tenant.ID.String()
			if err := db.Table("tenants").Insert(ctx, values); err != nil {
				return err
			}
		}
		tenant.Domains = nil
		for _, domain := range domains {
			if err := addDomain(ctx, tenant.ID, domain); err != nil {
				return err
			}
			tenant.Domains = append(tenant.Domains, strings.ToLower(strings.TrimSpace(domain)))
		}

		return nil
	})
	if err != nil {
		return Tenant{}, err
	}

	if t.cfg.Mode == DatabasePerTenant {
		if err := t.prepareDatabase(ctx, tenant); err != nil {
			return tenant, fmt.Errorf("tenancy: the tenant %s was created, but its database wasn't: %w", tenant.ID, err)
		}
	}

	return tenant, nil
}

// AddDomain adds domain to the tenant whose key is id.
func AddDomain(ctx context.Context, id any, domain string) error {
	tenant, err := Find(ctx, id)
	if err != nil {
		return err
	}

	return addDomain(centralQueries(ctx), tenant.ID, domain)
}

func addDomain(ctx context.Context, id Key, domain string) error {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" {
		return errors.New("tenancy: a domain can't be empty")
	}
	now := date.Now(ctx)

	return db.Table("tenant_domains").Insert(ctx, db.Values{
		"domain":     domain,
		"tenant_id":  id.Raw(),
		"created_at": now,
		"updated_at": now,
	})
}

// RemoveDomain removes domain from whichever tenant owns it.
func RemoveDomain(ctx context.Context, domain string) error {
	_, err := db.Table("tenant_domains").
		WhereEq("domain", strings.ToLower(strings.TrimSpace(domain))).
		Delete(centralQueries(ctx))

	return err
}

// Delete deletes the tenant whose key is id and its domains. In database
// mode it closes the tenant's database pool but leaves the database itself
// in place; drop it yourself once you no longer need its data.
func Delete(ctx context.Context, id any) error {
	t := From(ctx)
	tenant, err := Find(ctx, id)
	if err != nil {
		return err
	}
	err = db.Transaction(centralQueries(ctx), func(ctx context.Context) error {
		if _, err := db.Table("tenant_domains").WhereEq("tenant_id", tenant.ID.Raw()).Delete(ctx); err != nil {
			return err
		}
		_, err := db.Table("tenants").WhereEq("id", tenant.ID.Raw()).Delete(ctx)

		return err
	})
	if err != nil {
		return err
	}
	t.forget(tenant.ID)

	return nil
}
