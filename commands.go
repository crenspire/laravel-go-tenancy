package tenancy

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"reflect"
	"slices"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/console"
)

// selected returns the tenants that a --tenants option names, or every
// tenant when it is empty.
func selected(ctx context.Context, keys string) ([]Tenant, error) {
	if strings.TrimSpace(keys) == "" {
		return All(ctx)
	}
	var tenants []Tenant
	for _, key := range strings.Split(keys, ",") {
		tenant, err := Find(ctx, strings.TrimSpace(key))
		if err != nil {
			return nil, err
		}
		tenants = append(tenants, tenant)
	}

	return tenants, nil
}

// listCommand is tenants:list.
type listCommand struct{}

func (*listCommand) Name() string        { return "tenants:list" }
func (*listCommand) Description() string { return "List the tenants and their domains" }

func (*listCommand) Run(ctx context.Context, c *console.Console) error {
	tenants, err := All(ctx)
	if err != nil {
		return err
	}
	if len(tenants) == 0 {
		c.Info("There are no tenants.")
		return nil
	}
	rows := make([][]string, len(tenants))
	for i, tenant := range tenants {
		rows[i] = []string{tenant.ID.String(), tenant.Name, strings.Join(tenant.Domains, ", "), tenant.CreatedAt.Format("2006-01-02 15:04")}
	}
	c.Table([]string{"ID", "Name", "Domains", "Created"}, rows)

	return nil
}

// createCommand is tenants:create.
type createCommand struct {
	id string
}

func (*createCommand) Name() string { return "tenants:create" }
func (*createCommand) Description() string {
	return "Create a tenant, and in database mode its migrated database"
}

func (cmd *createCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.id, "id", "", "The tenant's `key`, required for string keys, generated otherwise")
}

func (*createCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "NAME", Description: "The tenant's name", Required: true},
		{Name: "DOMAIN", Description: "The tenant's domains or subdomain labels", Many: true},
	}
}

func (cmd *createCommand) Run(ctx context.Context, c *console.Console) error {
	if len(c.Args) == 0 {
		return errors.New("tenants:create needs the tenant's name")
	}
	tenant := Tenant{Name: c.Args[0], Domains: c.Args[1:]}
	if cmd.id != "" {
		id, err := ParseKey(From(ctx).cfg.KeyType, cmd.id)
		if err != nil {
			return err
		}
		tenant.ID = id
	}
	created, err := Create(ctx, tenant)
	if err != nil {
		return err
	}
	c.Successf("Created the tenant %s (%s).", created.Name, created.ID)

	return nil
}

// migrateCommand is tenants:migrate.
type migrateCommand struct {
	tenants string
	fresh   bool
}

func (*migrateCommand) Name() string { return "tenants:migrate" }
func (*migrateCommand) Description() string {
	return "Run the tenant migrations on each tenant's database"
}

func (cmd *migrateCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.tenants, "tenants", "", "Migrate only the tenants with these comma-separated `keys`")
	flags.BoolVar(&cmd.fresh, "fresh", false, "Drop every table of each tenant's database first")
}

func (cmd *migrateCommand) Run(ctx context.Context, c *console.Console) error {
	t := From(ctx)
	if t.cfg.Mode != DatabasePerTenant {
		return errors.New("tenants:migrate runs only in database mode (TENANCY_MODE=database); in single mode, migrate migrates every tenant's tables")
	}
	if len(t.cfg.TenantMigrations) == 0 {
		c.Warn("There are no tenant migrations: list them in Config.TenantMigrations.")
		return nil
	}
	tenants, err := selected(ctx, cmd.tenants)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		ran, err := Migrate(ctx, tenant, cmd.fresh)
		if err != nil {
			return fmt.Errorf("tenant %s: %w", tenant.ID, err)
		}
		c.Stepf("Tenant %s (%s): ran %d migrations.", tenant.ID, tenant.Name, ran)
	}

	return nil
}

// runCommand is tenants:run.
type runCommand struct {
	tenants string
}

func (*runCommand) Name() string        { return "tenants:run" }
func (*runCommand) Description() string { return "Run a tenant command as each tenant" }

func (cmd *runCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&cmd.tenants, "tenants", "", "Run only as the tenants with these comma-separated `keys`")
}

func (*runCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "COMMAND", Description: "A command in Config.TenantCommands, then its options and arguments after --", Required: true, Many: true},
	}
}

func (cmd *runCommand) Run(ctx context.Context, c *console.Console) error {
	t := From(ctx)
	if len(c.Args) == 0 {
		return errors.New("tenants:run needs the name of the command to run")
	}
	name, args := c.Args[0], slices.Clone(c.Args[1:])
	i := slices.IndexFunc(t.cfg.TenantCommands, func(command laravel.Command) bool { return command.Name() == name })
	if i < 0 {
		var names []string
		for _, command := range t.cfg.TenantCommands {
			names = append(names, command.Name())
		}
		return fmt.Errorf("tenants:run runs the commands in Config.TenantCommands (%s), not %s", strings.Join(names, ", "), name)
	}
	tenants, err := selected(ctx, cmd.tenants)
	if err != nil {
		return err
	}

	defer func(saved []string) { c.Args = saved }(c.Args)
	for _, tenant := range tenants {
		command := fresh(t.cfg.TenantCommands[i])
		flags := flag.NewFlagSet(name, flag.ContinueOnError)
		flags.SetOutput(c.Stderr())
		if flagged, ok := command.(interface{ Flags(*flag.FlagSet) }); ok {
			flagged.Flags(flags)
		}
		if err := flags.Parse(args); err != nil {
			return err
		}
		c.Args = flags.Args()
		c.Stepf("Tenant %s (%s): %s", tenant.ID, tenant.Name, name)
		if err := Run(ctx, tenant, func(ctx context.Context) error { return command.Run(ctx, c) }); err != nil {
			return fmt.Errorf("tenant %s: %w", tenant.ID, err)
		}
	}

	return nil
}

// fresh returns a copy of a command that is a pointer to a struct, so each
// run starts from the command's defaults.
func fresh(command laravel.Command) laravel.Command {
	v := reflect.ValueOf(command)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return command
	}
	copied := reflect.New(v.Elem().Type())
	copied.Elem().Set(v.Elem())

	return copied.Interface().(laravel.Command)
}
