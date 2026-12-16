package tenancy

import (
	"context"
	"errors"

	"go.laravel.com/db"
	"go.laravel.com/log"
	"go.laravel.com/queue"
)

// ContextKey is the name of the hidden log value that carries the current
// tenant's key into queued jobs and queued listeners. Laravel serializes
// hidden log values with each job, and [Resume] reads this one back.
const ContextKey = "tenancy.tenant"

// LogKey is the log value that every log line written in a tenant's context
// carries, holding the tenant's key.
const LogKey = "tenant"

// stateKey is the context key of the current tenant.
type stateKey struct{}

// state is what a tenant's context carries.
type state struct {
	tenant Tenant
	// central is the database that the tenant was entered from, which holds
	// the tenants table in database mode. It is nil in single mode, where
	// the context's own connection is central.
	central *db.DB
}

// stateOf returns the tenant state that ctx carries, or nil.
func stateOf(ctx context.Context) *state {
	st, _ := ctx.Value(stateKey{}).(*state)

	return st
}

// Current returns the tenant that ctx runs as, and reports whether there is
// one. A request behind the Identify middleware, the fn of [Run], and a job
// behind [JobMiddleware] run as a tenant.
func Current(ctx context.Context) (Tenant, bool) {
	if st := stateOf(ctx); st != nil {
		return st.tenant, true
	}

	return Tenant{}, false
}

// ID returns the key of the tenant that ctx runs as, and reports whether
// there is one.
func ID(ctx context.Context) (Key, bool) {
	tenant, ok := Current(ctx)

	return tenant.ID, ok
}

// Run runs fn with a copy of ctx that runs as tenant: [Current] returns the
// tenant, log lines and queued jobs carry its key, and in database mode
// every query runs on the tenant's database. Use it in commands, jobs,
// scheduled tasks, and tests:
//
//	err := tenancy.Run(ctx, tenant, func(ctx context.Context) error {
//		return reports.Send(ctx)
//	})
func Run(ctx context.Context, tenant Tenant, fn func(ctx context.Context) error) error {
	ctx, err := From(ctx).enter(ctx, tenant)
	if err != nil {
		return err
	}

	return fn(ctx)
}

// RunValue is [Run] for a function that returns a value.
func RunValue[T any](ctx context.Context, tenant Tenant, fn func(ctx context.Context) (T, error)) (T, error) {
	ctx, err := From(ctx).enter(ctx, tenant)
	if err != nil {
		var zero T
		return zero, err
	}

	return fn(ctx)
}

// Each runs fn as every tenant in turn, in the order of their keys, and
// stops at the first error.
func Each(ctx context.Context, fn func(ctx context.Context, tenant Tenant) error) error {
	tenants, err := All(ctx)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		if err := Run(ctx, tenant, func(ctx context.Context) error { return fn(ctx, tenant) }); err != nil {
			return err
		}
	}

	return nil
}

// Central runs fn with a copy of ctx that runs as no tenant, on the central
// database, such as to read a central table while serving a tenant's
// request in database mode.
func Central(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(central(ctx))
}

// central returns a copy of ctx that runs as no tenant on the central
// database.
func central(ctx context.Context) context.Context {
	st := stateOf(ctx)
	if st == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, stateKey{}, (*state)(nil))
	ctx = log.WithoutHidden(log.Without(ctx, LogKey), ContextKey)
	if st.central != nil {
		ctx = st.central.Context(ctx)
	}

	return ctx
}

// centralQueries returns ctx, or in database mode a copy of it whose
// queries run on the central database, for the tenants tables.
func centralQueries(ctx context.Context) context.Context {
	if st := stateOf(ctx); st != nil && st.central != nil {
		return st.central.Context(ctx)
	}

	return ctx
}

// enter returns a copy of ctx that runs as tenant.
func (t *Tenancy) enter(ctx context.Context, tenant Tenant) (context.Context, error) {
	if tenant.ID.IsZero() {
		return nil, errors.New("tenancy: the tenant has no key")
	}

	st := &state{tenant: tenant}
	if t.cfg.Mode == DatabasePerTenant {
		// The database the tenant is entered from is central, unless ctx
		// already runs as another tenant.
		st.central = db.From(ctx)
		if outer := stateOf(ctx); outer != nil && outer.central != nil {
			st.central = outer.central
		}
	}

	ctx = context.WithValue(ctx, stateKey{}, st)
	ctx = log.With(ctx, LogKey, tenant.ID.String())
	ctx = log.WithHidden(ctx, ContextKey, tenant.ID.String())
	if t.cfg.Mode == DatabasePerTenant {
		conn, err := t.connection(ctx, tenant)
		if err != nil {
			return nil, err
		}
		ctx = conn.Context(ctx)
	}

	return ctx, nil
}

// Resume returns a copy of ctx that runs as the tenant whose key ctx's hidden
// log values carry, as they do in a job or a queued listener dispatched as a
// tenant. It returns ctx unchanged when ctx already runs as a tenant or
// carries no tenant's key, and an error when the tenant no longer exists.
//
// Queued listeners have no middleware, so start them with Resume:
//
//	func SendInvoice(ctx context.Context, e billing.InvoicePaid) error {
//		ctx, err := tenancy.Resume(ctx)
//		if err != nil {
//			return err
//		}
//		// ...
//	}
func Resume(ctx context.Context) (context.Context, error) {
	if stateOf(ctx) != nil {
		return ctx, nil
	}
	text, ok := log.Hidden[string](ctx, ContextKey)
	if !ok || text == "" {
		return ctx, nil
	}
	tenant, err := Find(ctx, text)
	if err != nil {
		return ctx, err
	}

	return From(ctx).enter(ctx, tenant)
}

// JobMiddleware runs a job as the tenant it was dispatched as. Laravel
// carries the tenant's key into the job with the job's log values; add the
// middleware to each tenant-aware job:
//
//	func (j SendReport) Middleware() []queue.Middleware {
//		return []queue.Middleware{tenancy.JobMiddleware}
//	}
//
// When the tenant no longer exists, the job is deleted rather than retried.
var JobMiddleware queue.Middleware = func(ctx context.Context, next func(ctx context.Context) error) error {
	resumed, err := Resume(ctx)
	switch {
	case db.IsNotFound(err):
		return queue.Delete()
	case err != nil:
		return err
	}

	return next(resumed)
}
