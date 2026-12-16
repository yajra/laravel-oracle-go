package oracle

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

// Schema compiles and executes Oracle DDL. Use one blueprint per migration.
type Schema struct{ cfg Config }

func (c Config) Schema() Schema {
	cfg := c.grammar()
	cfg.Username = c.Username
	return Schema{cfg: cfg}
}
func (s *Service) Schema() Schema { return s.config.Schema() }

// physical returns the explicit owner (if any) and the prefixed object name.
// Leave an implicit owner unresolved until execution on the writer.
func (c Config) physical(name string) (string, string) {
	owner, table, ok := strings.Cut(name, ".")
	if !ok {
		owner, table = c.SchemaPrefix, name
	}
	return strings.ToUpper(owner), strings.ToUpper(c.Prefix + table)
}
func qualified(owner, name string) string {
	if owner != "" {
		return quote(owner) + "." + quote(name)
	}
	return quote(name)
}
func (c Config) object(name string) string { return qualified(c.physical(name)) }
func (c Config) serialObject(table, column, suffix string) string {
	owner, name := c.physical(table)
	return qualified(owner, truncate(name+"_"+column+"_"+suffix, cmp.Or(c.MaxNameLen, 30)))
}

func (s Schema) CreateSQL(name string, define func(*Blueprint)) ([]string, error) {
	return s.compile(name, define, true)
}
func (s Schema) AlterSQL(name string, define func(*Blueprint)) ([]string, error) {
	return s.compile(name, define, false)
}
func (s Schema) compile(name string, define func(*Blueprint), create bool) ([]string, error) {
	if err := s.cfg.validateGrammar(); err != nil {
		return nil, err
	}
	if name == "" || define == nil || strings.Count(name, ".") > 1 {
		return nil, errors.New("oracle: missing table definition or invalid table name")
	}
	b := &Blueprint{cfg: s.cfg, name: name}
	define(b)
	if b.err != nil {
		return nil, b.err
	}
	if create && len(b.columns) == 0 {
		return nil, errors.New("oracle: a new table needs columns")
	}
	table := s.cfg.object(name)
	var cols, extra []string
	var generated *Column
	for _, col := range b.columns {
		sql, err := col.sql(level(s.cfg.ServerVersion))
		if err != nil {
			return nil, err
		}
		cols = append(cols, sql)
		if col.identity || col.auto {
			if generated != nil {
				return nil, errors.New("oracle: only one auto-increment column is supported")
			}
			generated = col
		}
		if col.comment != "" {
			extra = append(extra, "comment on column "+table+"."+quote(col.name)+" is "+literal(col.comment))
		}
		if col.spatial {
			extra = append(extra, b.spatialSQL(col.name, col.srid, true, ""))
		}
	}
	if b.comment != "" {
		extra = append(extra, "comment on table "+table+" is "+literal(b.comment))
	}
	for _, kind := range []string{"foreign", "primary", "unique"} {
		for _, key := range b.keys {
			if key.kind != kind {
				continue
			}
			if create && kind != "unique" {
				cols = append(cols, key.constraint())
			} else {
				extra = append(extra, "alter table "+table+" add "+key.constraint())
			}
		}
	}
	for _, key := range b.keys {
		idx := quote(key.name)
		switch key.kind {
		case "index":
			sql := "create index " + idx + " on " + table + " ( " + quoted(key.columns) + " )"
			if key.online {
				sql += " online"
			}
			extra = append(extra, sql)
		case "vectorindex":
			extra = append(extra, "create vector index "+idx+" on "+table+" ( "+quoted(key.columns)+" ) organization neighbor partitions distance cosine")
		case "spatialindex":
			indexType := "mdsys.spatial_index"
			if level(s.cfg.ServerVersion) >= 1202 {
				indexType += "_v2"
			}
			ddl := "create index " + idx + " on " + table + " ( " + quoted(key.columns) + " ) indextype is " + indexType
			extra = append(extra, b.spatialSQL(key.columns[0], 0, false, ddl))
		case "fulltext":
			statements, err := key.textSQL(table)
			if err != nil {
				return nil, err
			}
			extra = append(extra, statements...)
		}
	}
	if generated != nil && generated.auto {
		seq := s.cfg.serialObject(name, generated.name, "seq")
		trg := s.cfg.serialObject(name, generated.name, "trg")
		col := quote(generated.name)
		opts := SequenceOptions{Start: generated.start, Increment: generated.step}
		extra = append(extra, opts.sql(seq), incrementTrigger(table, col, trg, seq))
	}
	if len(cols) == 0 {
		return extra, nil
	}
	if !create {
		// Laravel issues one ADD per column. Oracle commits each statement,
		// so retaining these boundaries matters if a later addition fails.
		statements := make([]string, 0, len(cols)+len(extra))
		for _, column := range cols {
			statements = append(statements, "alter table "+table+" add ( "+column+" )")
		}
		return append(statements, extra...), nil
	}
	prefix, suffix := "create table "+table, ""
	if b.temporary {
		prefix = "create global temporary table " + table
		suffix = " on commit preserve rows"
	}
	return append([]string{prefix + " ( " + strings.Join(cols, ", ") + " )" + suffix}, extra...), nil
}

func (s Schema) Create(ctx context.Context, table string, define func(*Blueprint)) error {
	return s.apply(ctx, table, define, true)
}
func (s Schema) Alter(ctx context.Context, table string, define func(*Blueprint)) error {
	return s.apply(ctx, table, define, false)
}
func (s Schema) apply(ctx context.Context, table string, define func(*Blueprint), create bool) error {
	statements, err := s.compile(table, define, create)
	if err != nil {
		return err
	}
	return withWriter(ctx, func(conn *sql.Conn) error {
		for i, stmt := range statements {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("oracle: schema statement %d of %d for %s: %w", i+1, len(statements), table, err)
			}
		}
		return nil
	})
}

// withWriter keeps metadata probes and DDL on the same physical session.
// An application can change CURRENT_SCHEMA independently of the login.
func withWriter(ctx context.Context, fn func(*sql.Conn) error) error {
	d, err := database(ctx)
	if err != nil {
		return err
	}
	if d.InTransaction() {
		return errors.New("oracle: DDL would implicitly commit the active transaction")
	}
	conn, err := d.Pool().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(conn)
}

func (s Schema) Rename(ctx context.Context, from, to string) error {
	return executeDDL(ctx, "alter table "+s.cfg.object(from)+" rename to "+quote(s.cfg.Prefix+to))
}
func (s Schema) RenameColumn(ctx context.Context, table, from, to string) error {
	return executeDDL(ctx, "alter table "+s.cfg.object(table)+" rename column "+quote(from)+" to "+quote(to))
}
func (s Schema) RenameIndex(ctx context.Context, from, to string) error {
	return executeDDL(ctx, "alter index "+Quote(from)+" rename to "+quote(to))
}
func (s Schema) DropIndex(ctx context.Context, name string) error {
	return executeDDL(ctx, "drop index "+Quote(name))
}
func (s Schema) DropConstraint(ctx context.Context, table, key string) error {
	return executeDDL(ctx, "alter table "+s.cfg.object(table)+" drop constraint "+quote(key))
}
func (s Schema) DropPrimary(ctx context.Context, table string) error {
	return executeDDL(ctx, "alter table "+s.cfg.object(table)+" drop primary key")
}
func (s Schema) SetVisible(ctx context.Context, table, column string, visible bool) error {
	if level(s.cfg.ServerVersion) < 1200 {
		return errors.New("oracle: invisible columns require 12c or newer")
	}
	state := "invisible"
	if visible {
		state = "visible"
	}
	return executeDDL(ctx, "alter table "+s.cfg.object(table)+" modify ("+quote(column)+" "+state+")")
}

// Change modifies one existing column. Repeating the current NULL constraint
// can raise ORA-01451 or ORA-01442, so inspect nullability before compiling.
func (s Schema) Change(ctx context.Context, table string, define func(*Blueprint)) error {
	b := &Blueprint{cfg: s.cfg, name: table}
	define(b)
	if b.err != nil {
		return b.err
	}
	if len(b.columns) != 1 || len(b.keys) > 0 {
		return errors.New("oracle: Change requires exactly one column")
	}
	col := b.columns[0]
	if col.virtual != "" || col.identity || col.auto || col.invisible {
		return errors.New("oracle: use a separate operation to change generated columns or visibility")
	}
	return withWriter(ctx, func(conn *sql.Conn) error {
		owner, name := s.cfg.physical(table)
		var nullable string
		err := conn.QueryRowContext(ctx, "select nullable from all_tab_columns where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and table_name=? and column_name=?", owner, name, strings.ToUpper(col.name)).Scan(&nullable)
		if err != nil {
			return err
		}
		part, err := col.sql(level(s.cfg.ServerVersion))
		if err != nil {
			return err
		}
		if (nullable == "Y") == col.nullable {
			if col.nullable {
				part = strings.TrimSuffix(part, " null")
			} else {
				part = strings.TrimSuffix(part, " not null")
			}
		}
		_, err = conn.ExecContext(ctx, "alter table "+s.cfg.object(table)+" modify ("+part+")")
		return err
	})
}

func preferenceName(index string) string {
	if len(index+"_preference") <= 30 {
		return index + "_preference"
	}
	return fmt.Sprintf("%s_%08x_preference", truncate(index, 10), crc32.ChecksumIEEE([]byte(strings.ToUpper(index))))
}
func (k *Key) textSQL(table string) ([]string, error) {
	var stmts []string
	parameters := "sync(on commit)"
	if len(k.columns) > 1 {
		if !simpleName.MatchString(k.name) {
			return nil, errors.New("oracle: multi-column text index needs a simple preference name")
		}
		pref := preferenceName(k.name)
		stmts = append(stmts, "begin ctxsys.ctx_ddl.create_preference("+literal(pref)+", 'MULTI_COLUMN_DATASTORE'); ctxsys.ctx_ddl.set_attribute("+literal(pref)+", 'COLUMNS', "+literal(quoted(k.columns))+"); end;")
		parameters = "datastore " + pref + " " + parameters
	}
	for i, col := range k.columns {
		idx := k.name
		if len(k.columns) > 1 {
			idx += "_" + strconv.Itoa(i)
		}
		stmts = append(stmts, "create index "+quote(idx)+" on "+table+" ("+quote(col)+") indextype is ctxsys.context parameters ("+literal(parameters)+")")
	}
	return stmts, nil
}
