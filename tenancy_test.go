package tenancy_test

import (
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/model"
	"go.laravel.com/web"

	"github.com/crenspire/laravel-go-tenancy"
)

func TestTenantsAreCreatedAndFound(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()

	acme := createTenant(t, ctx, "Acme", "acme.test", "Acme.example")
	createTenant(t, ctx, "Globex", "globex.test")

	if _, ok := acme.ID.Int64(); !ok {
		t.Fatalf("got key %v, want an integer key", acme.ID)
	}

	found, err := tenancy.Find(ctx, acme.ID.String())
	must(t, err)
	if found.Name != "Acme" || strings.Join(found.Domains, ",") != "acme.example,acme.test" {
		t.Fatalf("got %+v", found)
	}

	byDomain, err := tenancy.FindByDomain(ctx, "ACME.test")
	must(t, err)
	if byDomain.ID != acme.ID {
		t.Fatalf("got %v, want %v", byDomain.ID, acme.ID)
	}

	if _, err := tenancy.FindByDomain(ctx, "nobody.test"); !tenancy.IsNotFound(err) {
		t.Fatalf("got %v, want a not found error", err)
	}

	all, err := tenancy.All(ctx)
	must(t, err)
	if len(all) != 2 {
		t.Fatalf("got %d tenants, want 2", len(all))
	}

	must(t, tenancy.Delete(ctx, acme.ID))
	client.AssertDatabaseMissing("tenant_domains", map[string]any{"domain": "acme.test"})
	if _, err := tenancy.Find(ctx, acme.ID); !tenancy.IsNotFound(err) {
		t.Fatalf("got %v, want a not found error", err)
	}
}

func TestStringKeysMustBeGiven(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_KEY_TYPE": "string"}))
	ctx := client.Context()

	if _, err := tenancy.Create(ctx, tenancy.Tenant{Name: "Acme"}); err == nil {
		t.Fatal("got no error, want one for a missing string key")
	}

	acme, err := tenancy.Create(ctx, tenancy.Tenant{ID: tenancy.StringID("acme"), Name: "Acme"})
	must(t, err)

	found, err := tenancy.Find(ctx, "acme")
	must(t, err)
	if found.ID != acme.ID {
		t.Fatalf("got %v, want %v", found.ID, acme.ID)
	}
}

func TestUUIDKeysAreGenerated(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_KEY_TYPE": "uuid"}))
	ctx := client.Context()

	acme := createTenant(t, ctx, "Acme")
	if len(acme.ID.String()) != 36 {
		t.Fatalf("got key %q, want a UUID", acme.ID)
	}
	_, err := tenancy.Find(ctx, acme.ID)
	must(t, err)
}

func TestTheDomainIdentifiesTheTenant(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_CENTRAL_DOMAINS": "example.com"}))
	createTenant(t, client.Context(), "Acme", "acme.test")

	client.Get("http://acme.test/whoami").AssertOK().AssertSee("Acme")
	client.Get("http://unknown.test/whoami").AssertNotFound()
	client.Get("http://example.com/whoami").AssertOK().AssertSee("central")
	client.Get("http://unknown.test/optional").AssertNotFound()
}

func TestTheSubdomainIdentifiesTheTenant(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{
		"TENANCY_IDENTIFY":        "domain,subdomain",
		"TENANCY_CENTRAL_DOMAINS": "example.com",
	}))
	createTenant(t, client.Context(), "Acme", "acme")
	createTenant(t, client.Context(), "Globex", "globex.test")

	client.Get("http://acme.example.com/whoami").AssertOK().AssertSee("Acme")
	client.Get("http://globex.test/whoami").AssertOK().AssertSee("Globex")
	client.Get("http://nobody.example.com/whoami").AssertNotFound()
}

func TestTheHeaderIdentifiesTheTenant(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_IDENTIFY": "header"}))
	acme := createTenant(t, client.Context(), "Acme")

	client.WithHeader("X-Tenant", acme.ID.String()).Get("/whoami").AssertOK().AssertSee("Acme")
	client.WithHeader("X-Tenant", "999").Get("/whoami").AssertNotFound()
	client.WithHeader("X-Tenant", "not-a-number").Get("/whoami").AssertNotFound()
	client.Get("/whoami").AssertNotFound()
	client.Get("/optional").AssertOK().AssertSee("central")
}

func TestThePathIdentifiesTheTenant(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_IDENTIFY": "path"}))
	acme := createTenant(t, client.Context(), "Acme")

	client.Get("/t/" + acme.ID.String() + "/whoami").AssertOK().AssertSee("Acme")
	client.Get("/t/999/whoami").AssertNotFound()
}

func TestAResolverIdentifiesTheTenant(t *testing.T) {
	ten := tenancy.New(func(cfg *tenancy.Config) {
		cfg.Resolver = func(r *web.Request) (*tenancy.Tenant, error) {
			name := r.URL.Query().Get("team")
			if name == "" {
				return nil, nil
			}
			tenant, err := tenancy.FindByDomain(r, name)
			if err != nil {
				return nil, err
			}

			return &tenant, nil
		}
	})
	client := newApp(t, ten)
	createTenant(t, client.Context(), "Acme", "acme")

	client.Get("/whoami?team=acme").AssertOK().AssertSee("Acme")
	client.Get("/whoami?team=nobody").AssertNotFound()
}

func TestANotFoundStatusOfZeroContinuesAsCentral(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"TENANCY_NOT_FOUND_STATUS": "0"}))

	client.Get("http://unknown.test/whoami").AssertOK().AssertSee("central")
}

func TestScopedQueriesAndFillKeepTenantsApart(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")
	globex := createTenant(t, ctx, "Globex")

	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		if err := model.Create(ctx, &Project{Name: "Rocket"}); err != nil {
			return err
		}
		return model.Create(ctx, &Project{Name: "Anvil"})
	}))
	must(t, tenancy.Run(ctx, globex, func(ctx context.Context) error {
		return model.Create(ctx, &Project{Name: "Hammock"})
	}))

	acmeID, _ := acme.ID.Int64()
	client.AssertDatabaseHas("projects", map[string]any{"name": "Rocket", "tenant_id": acmeID})

	count := func(ctx context.Context) int {
		n, err := tenancy.Scoped[Project](ctx).Count(ctx)
		must(t, err)
		return n
	}
	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		if got := count(ctx); got != 2 {
			t.Errorf("acme sees %d projects, want 2", got)
		}
		return nil
	}))
	must(t, tenancy.Run(ctx, globex, func(ctx context.Context) error {
		if got := count(ctx); got != 1 {
			t.Errorf("globex sees %d projects, want 1", got)
		}
		return nil
	}))
	if got := count(ctx); got != 0 {
		t.Errorf("no tenant sees %d projects, want 0", got)
	}
}

func TestFillAndVerifyRefuseAnotherTenantsRows(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")
	globex := createTenant(t, ctx, "Globex")
	globexID, _ := globex.ID.Int64()

	err := tenancy.Run(ctx, acme, func(ctx context.Context) error {
		return model.Create(ctx, &Project{Name: "Stolen", TenantID: globexID})
	})
	var wrong *tenancy.WrongTenantError
	if !errors.As(err, &wrong) {
		t.Fatalf("got %v, want a WrongTenantError", err)
	}

	var project Project
	must(t, tenancy.Run(ctx, globex, func(ctx context.Context) error {
		project = Project{Name: "Hammock"}
		return model.Create(ctx, &project)
	}))
	err = tenancy.Run(ctx, acme, func(ctx context.Context) error {
		return model.Delete(ctx, &project)
	})
	if !errors.As(err, &wrong) {
		t.Fatalf("got %v, want a WrongTenantError", err)
	}
}

func TestCacheKeysAndPathsArePrefixed(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")

	if got := tenancy.CacheKey(ctx, "plan"); got != "plan" {
		t.Errorf("got %q centrally, want plan", got)
	}
	if got := tenancy.Path(ctx, "a.pdf"); got != "a.pdf" {
		t.Errorf("got %q centrally, want a.pdf", got)
	}
	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		id := acme.ID.String()
		if got := tenancy.CacheKey(ctx, "plan"); got != "tenant_"+id+":plan" {
			t.Errorf("got %q", got)
		}
		if got := tenancy.Path(ctx, "/invoices/a.pdf"); got != "tenants/"+id+"/invoices/a.pdf" {
			t.Errorf("got %q", got)
		}
		return nil
	}))
}

func TestTheTenancyCacheStoreKeepsTenantsApart(t *testing.T) {
	client := newApp(t, nil, env(map[string]string{"CACHE_STORE": "tenancy"}))
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")
	globex := createTenant(t, ctx, "Globex")

	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		return cache.Put(ctx, "plan", "pro", time.Hour)
	}))
	must(t, tenancy.Run(ctx, globex, func(ctx context.Context) error {
		if _, ok, err := cache.Get[string](ctx, "plan"); err != nil || ok {
			t.Errorf("globex read acme's value: %v %v", ok, err)
		}
		return nil
	}))
	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		plan, ok, err := cache.Get[string](ctx, "plan")
		if err != nil || !ok || plan != "pro" {
			t.Errorf("got %q %v %v, want pro", plan, ok, err)
		}
		if err := cache.Flush(ctx); !errors.Is(err, tenancy.ErrFlushTenantCache) {
			t.Errorf("got %v, want ErrFlushTenantCache", err)
		}
		return nil
	}))
}

func TestJobsResumeTheTenantTheyWereDispatchedAs(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")

	// A worker restores the hidden log values a job was dispatched with.
	dispatched := log.WithHidden(ctx, tenancy.ContextKey, acme.ID.String())

	var ran tenancy.Tenant
	err := tenancy.JobMiddleware(dispatched, func(ctx context.Context) error {
		ran, _ = tenancy.Current(ctx)
		return nil
	})
	must(t, err)
	if ran.ID != acme.ID {
		t.Fatalf("the job ran as %v, want %v", ran.ID, acme.ID)
	}

	// Run puts the hidden value on the context, so jobs dispatched as a
	// tenant carry it.
	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		if got, ok := log.Hidden[string](ctx, tenancy.ContextKey); !ok || got != acme.ID.String() {
			t.Errorf("got %q %v, want the tenant's key", got, ok)
		}
		return nil
	}))

	gone := log.WithHidden(ctx, tenancy.ContextKey, "999")
	if _, err := tenancy.Resume(gone); !tenancy.IsNotFound(err) {
		t.Fatalf("got %v, want a not found error", err)
	}
}

func TestCentralLeavesTheTenant(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	acme := createTenant(t, ctx, "Acme")

	must(t, tenancy.Run(ctx, acme, func(ctx context.Context) error {
		return tenancy.Central(ctx, func(ctx context.Context) error {
			if _, ok := tenancy.Current(ctx); ok {
				t.Error("Central still runs as a tenant")
			}
			if _, ok := log.Value(ctx, tenancy.LogKey); ok {
				t.Error("Central still logs the tenant")
			}
			return nil
		})
	}))
}

func TestEachRunsAsEveryTenant(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	createTenant(t, ctx, "Acme")
	createTenant(t, ctx, "Globex")

	var names []string
	must(t, tenancy.Each(ctx, func(ctx context.Context, tenant tenancy.Tenant) error {
		current, _ := tenancy.Current(ctx)
		names = append(names, current.Name)
		return nil
	}))
	if strings.Join(names, ",") != "Acme,Globex" {
		t.Fatalf("got %v", names)
	}
}

func TestTheCommandsCreateAndListTenants(t *testing.T) {
	client := newApp(t, nil)

	client.Command("tenants:create Acme acme.test acme.example.com").
		AssertSuccessful().
		AssertErrorOutputContains("Created the tenant Acme")
	client.AssertDatabaseHas("tenant_domains", map[string]any{"domain": "acme.example.com"})

	client.Command("tenants:list").AssertSuccessful().AssertOutputContains("acme.test")

	client.Command("tenants:migrate").AssertFailed()
}

func TestTenantsRunRunsATenantCommand(t *testing.T) {
	ten := tenancy.New(func(cfg *tenancy.Config) {
		cfg.TenantCommands = []laravel.Command{&whoamiCommand{}}
	})
	client := newApp(t, ten)
	createTenant(t, client.Context(), "Acme")
	createTenant(t, client.Context(), "Globex")

	client.CommandArgs([]string{"tenants:run", "--", "test:whoami", "--greeting=hello"}).
		AssertSuccessful().
		AssertOutputContains("hello Acme").
		AssertOutputContains("hello Globex")

	client.Command("tenants:run nope").AssertFailed()
}

func TestInvalidSettingsStopTheApplication(t *testing.T) {
	cases := map[string]map[string]string{
		"mode":     {"TENANCY_MODE": "shared"},
		"key type": {"TENANCY_KEY_TYPE": "float"},
		"database": {"TENANCY_MODE": "database"},
		"identify": {"TENANCY_IDENTIFY": "cookie"},
		"status":   {"TENANCY_NOT_FOUND_STATUS": "200"},
	}
	for name, vars := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{
				Config:   laraveltest.Config(),
				Env:      config.NewEnv(vars),
				Packages: []laravel.Package{tenancy.New()},
			})
			if err == nil {
				t.Fatal("got no error, want one")
			}
		})
	}
}

// whoamiCommand is a tenant command of the test application.
type whoamiCommand struct {
	greeting string
}

func (*whoamiCommand) Name() string        { return "test:whoami" }
func (*whoamiCommand) Description() string { return "Greet the current tenant" }

func (cmd *whoamiCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.greeting, "greeting", "hi", "The `greeting`")
}

func (cmd *whoamiCommand) Run(ctx context.Context, c *console.Console) error {
	tenant, _ := tenancy.Current(ctx)
	c.Linef("%s %s", cmd.greeting, tenant.Name)

	return nil
}
