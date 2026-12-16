package tenancy

import (
	"slices"
	"strings"

	"go.laravel.com/web"
)

// Identify is the middleware that finds each request's tenant and runs the
// rest of the request as that tenant, as [Run] does. It tries each of
// Config.Identify in order, and the first identifier that the request
// carries decides:
//
//   - a request that names an existing tenant runs as it (a domain or
//     subdomain that no tenant owns lets the next identifier try);
//   - a request that names a tenant that doesn't exist, or that names none
//     on a host outside Config.CentralDomains, answers with
//     Config.NotFoundStatus (404 by default), or runs as no tenant when
//     that status is 0;
//   - a request on a central domain that names no tenant runs as no tenant.
//
// Attach it to your tenant routes, or add it everywhere with
// TENANCY_MIDDLEWARE:
//
//	route.Middleware(tenancy.Identify{}).Group(func(route *routing.Router) {
//		route.Get("/dashboard", dashboard.Show)
//	})
//
// In database mode, add it before the middleware that loads the signed-in
// user (TENANCY_MIDDLEWARE=global or web does), so users are read from the
// tenant's database.
type Identify struct {
	// Optional lets requests that name no tenant through as no tenant on
	// every host, rather than only on central domains.
	Optional bool
}

// Handle identifies the request's tenant.
func (m Identify) Handle(r *web.Request, next web.Next) *web.Response {
	t := From(r)
	if _, ok := Current(r); ok {
		return next(r)
	}

	tenant, named, err := t.identify(r)
	switch {
	case err != nil && !IsNotFound(err):
		return web.Fail(err)
	case err != nil || (!named && !m.Optional && !t.isCentral(r.Hostname())):
		if t.cfg.NotFoundStatus == 0 {
			return next(r)
		}
		return web.Abort(t.cfg.NotFoundStatus)
	case !named:
		return next(r)
	}

	ctx, err := t.enter(r, *tenant)
	if err != nil {
		return web.Fail(err)
	}

	return next(r.WithContext(ctx))
}

// identify returns the tenant that r names, and reports whether r names one
// at all. A tenant that r names but that doesn't exist is a
// [*NotFoundError].
func (t *Tenancy) identify(r *web.Request) (*Tenant, bool, error) {
	host := strings.ToLower(r.Hostname())
	// A host that no tenant owns may still be a tenant's subdomain, so a
	// domain that isn't found lets the next identifier try.
	var missing error
	for _, by := range t.cfg.Identify {
		var (
			tenant Tenant
			err    error
		)
		switch by {
		case ByDomain:
			if host == "" || t.isCentral(host) {
				continue
			}
			tenant, err = FindByDomain(r, host)
		case BySubdomain:
			label, ok := t.subdomain(host)
			if !ok {
				continue
			}
			tenant, err = FindByDomain(r, label)
		case ByHeader:
			value := strings.TrimSpace(r.Header.Get(t.cfg.Header))
			if value == "" {
				continue
			}
			tenant, err = Find(r, value)
		case ByPath:
			value := t.pathKey(r)
			if value == "" {
				continue
			}
			tenant, err = Find(r, value)
		case ByResolver:
			found, err := t.cfg.Resolver(r)
			if err != nil {
				return nil, true, err
			}
			if found == nil {
				continue
			}
			tenant = *found
		}
		if err != nil && IsNotFound(err) && (by == ByDomain || by == BySubdomain) {
			missing = err
			continue
		}
		if err != nil {
			return nil, true, err
		}

		return &tenant, true, nil
	}
	if missing != nil {
		return nil, true, missing
	}

	return nil, false, nil
}

// isCentral reports whether host is one of Config.CentralDomains.
func (t *Tenancy) isCentral(host string) bool {
	return slices.Contains(t.cfg.CentralDomains, strings.ToLower(host))
}

// subdomain returns the label of host before one of Config.CentralDomains,
// such as acme for acme.example.com.
func (t *Tenancy) subdomain(host string) (string, bool) {
	for _, central := range t.cfg.CentralDomains {
		label, ok := strings.CutSuffix(host, "."+central)
		if ok && label != "" && !strings.Contains(label, ".") {
			return label, true
		}
	}

	return "", false
}

// pathKey returns the tenant key in r's route parameter, or in global
// middleware, which runs before routing, the path's first segment.
func (t *Tenancy) pathKey(r *web.Request) string {
	if value := r.PathValue(t.cfg.PathParameter); value != "" {
		return value
	}
	if r.Route().URI != "" {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")

	return first
}
