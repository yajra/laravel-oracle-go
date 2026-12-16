package oracle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/db"
)

// Migrator runs the application's Laravel migrations on the Oracle connection
// in ctx. It can also be registered explicitly in laravel.Options.Commands.
type Migrator struct {
	Migrations []db.Migration
	// Table defaults to "migrations" and follows DB_PREFIX and DB_SCHEMA_PREFIX.
	Table string
	// Starting runs immediately before a pending migration.
	Starting func(string)
}

func (Migrator) Name() string        { return "oracle:migrate" }
func (Migrator) Description() string { return "Run pending Oracle migrations" }
func (m Migrator) Run(ctx context.Context, c *console.Console) error {
	starting := m.Starting
	m.Starting = func(name string) {
		c.Info(name)
		if starting != nil {
			starting(name)
		}
	}
	count, err := m.Migrate(ctx)
	if err == nil {
		c.Success(fmt.Sprintf("Applied %d Oracle migrations.", count))
	}
	return err
}

// Migrate runs pending migrations in name order, one transaction per record.
// Use NoTransaction for Oracle DDL. Its callback uses a separate writer
// connection while the tracking table is locked, so it must be safe to retry.
// The count includes only records committed before an error.
func (m Migrator) Migrate(ctx context.Context) (int, error) {
	m.Table = cmp.Or(m.Table, "migrations")
	if !simpleName.MatchString(m.Table) {
		return 0, errors.New("oracle: invalid migration table name")
	}
	plan := slices.Clone(m.Migrations)
	slices.SortFunc(plan, func(a, b db.Migration) int { return strings.Compare(a.Name, b.Name) })
	for i, step := range plan {
		if strings.TrimSpace(step.Name) == "" || len(step.Name) > 255 || step.Run == nil {
			return 0, errors.New("oracle: each migration needs a name of at most 255 bytes and a Run callback")
		}
		if i > 0 && step.Name == plan[i-1].Name {
			return 0, fmt.Errorf("oracle: duplicate migration %q", step.Name)
		}
	}
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	if conn.InTransaction() {
		return 0, errors.New("oracle: cannot migrate inside a transaction")
	}
	ctx = db.Writer(ctx)
	svc := From(ctx)
	schema := svc.Schema()
	exists, err := schema.HasTable(ctx, m.Table)
	if err != nil {
		return 0, err
	}
	if !exists {
		if err := schema.Create(ctx, m.Table, func(b *Blueprint) {
			b.ID()
			b.String("migration", 255)
			b.Integer("batch")
			b.Unique("", "migration")
		}); err != nil {
			return 0, fmt.Errorf("oracle: creating migration table: %w", err)
		}
	}
	records := svc.Table(m.Table)
	names, err := records.Select("migration").Get[string](ctx)
	if err != nil {
		return 0, err
	}
	ran := make(map[string]bool, len(names))
	for _, name := range names {
		ran[name] = true
	}
	count, batch := 0, 0
	for _, step := range plan {
		if ran[step.Name] {
			continue
		}
		applied, err := db.TransactionValue(ctx, func(tx context.Context) (bool, error) {
			// Recheck under the lock. Another deploy may have run this step
			// after the initial read. Fail fast if a deploy still holds it.
			if _, err := db.Exec(tx, "lock table "+svc.config.object(m.Table)+" in exclusive mode nowait"); err != nil {
				return false, fmt.Errorf("locking the migration table: %w", err)
			}
			if done, err := records.WhereEq("migration", step.Name).Exists(tx); err != nil || done {
				return false, err
			}
			if batch == 0 {
				last, err := records.Max[*int](tx, "batch")
				if err != nil {
					return false, err
				}
				batch = 1
				if last != nil {
					batch += *last
				}
			}
			runCtx := tx
			if step.NoTransaction {
				if conn.Pool().Stats().MaxOpenConnections == 1 {
					return false, errors.New("oracle: NoTransaction migrations need at least two writer connections")
				}
				runCtx = ctx
			}
			if m.Starting != nil {
				m.Starting(step.Name)
			}
			if err := step.Run(runCtx); err != nil {
				return false, err
			}
			return true, records.Insert(tx, db.Values{"migration": step.Name, "batch": batch})
		})
		if err != nil {
			return count, fmt.Errorf("oracle: migration %q failed: %w", step.Name, err)
		}
		if applied {
			count++
		}
	}
	return count, nil
}
