package oracle

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"go.laravel.com/db"
)

// ColumnInfo retains Oracle's underlying type and precision alongside the
// Laravel type. Generation holds a virtual expression, distinct from Default.
type ColumnInfo struct {
	db.ColumnInfo
	TypeName, Collation      string
	Length, Precision, Scale int
	Generation               *string
	Invisible                bool
}
type IndexInfo struct {
	db.IndexInfo
	Owner, Type string
	Directions  []string
}

func CurrentSchema(ctx context.Context) (string, error) {
	conn, err := database(ctx)
	if err != nil {
		return "", err
	}
	return conn.Writer().SelectOne[string](ctx, "select sys_context('USERENV','CURRENT_SCHEMA') from dual")
}
func ServerVersion(ctx context.Context) (string, error) {
	conn, err := database(ctx)
	if err != nil {
		return "", err
	}
	return conn.SelectOne[string](ctx, "select banner from v$version where rownum = 1")
}

// ThreadCount returns nil if the connected user cannot see V$SESSION.
func ThreadCount(ctx context.Context) (*int, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	n, err := conn.SelectOne[int](ctx, "select count(*) from v$session")
	if ErrorCode(err) == 942 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (s Schema) HasTable(ctx context.Context, table string) (bool, error) {
	return s.has(ctx, table, "select count(*) from all_tables where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and table_name=?")
}
func (s Schema) HasView(ctx context.Context, view string) (bool, error) {
	return s.has(ctx, view, "select count(*) from all_views where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and view_name=?")
}
func (s Schema) has(ctx context.Context, name, statement string) (bool, error) {
	conn, err := database(ctx)
	if err != nil {
		return false, err
	}
	owner, object := s.cfg.physical(name)
	n, err := conn.Writer().SelectOne[int](ctx, statement, owner, object)
	return n > 0, err
}
func (s Schema) Schemas(ctx context.Context) ([]string, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Writer().Select[string](ctx, "select lower(username) from all_users order by username")
}
func (s Schema) Tables(ctx context.Context) ([]db.TableInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Writer().Select[db.TableInfo](ctx, `select lower(table_name) as "name", lower(owner) as "schema" from all_tables
		where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and nested='NO' and secondary='N' order by table_name`, strings.ToUpper(s.cfg.SchemaPrefix))
}
func (s Schema) Views(ctx context.Context) ([]db.ViewInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Writer().Select[db.ViewInfo](ctx, `select lower(view_name) as "name", lower(owner) as "schema", text as "definition" from all_views
		where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) order by view_name`, strings.ToUpper(s.cfg.SchemaPrefix))
}
func (s Schema) Types(ctx context.Context) ([]db.TypeInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Writer().Select[db.TypeInfo](ctx, `select lower(type_name) as "name", lower(owner) as "schema", lower(typecode) as "kind" from all_types
		where owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) order by type_name`, strings.ToUpper(s.cfg.SchemaPrefix))
}

func (s Schema) Columns(ctx context.Context, table string) ([]ColumnInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	owner, name := s.cfg.physical(table)
	identity, collation, userDefined := "'NO'", "null", "c.hidden_column = 'NO'"
	if level(s.cfg.ServerVersion) >= 1200 {
		identity = "c.identity_column"
		userDefined = "c.user_generated = 'YES'"
	}
	if level(s.cfg.ServerVersion) >= 1202 {
		collation = "lower(c.collation)"
	}
	query := `select lower(c.column_name), lower(c.data_type), c.nullable, c.data_default, c.virtual_column, c.hidden_column,
		nvl(c.data_precision,0), nvl(c.data_scale,0),
		case when c.data_type in ('CHAR','VARCHAR','VARCHAR2','NCHAR','NVARCHAR2') then c.char_length else c.data_length end,
		m.comments, ` + identity + ", " + collation + `
		from all_tab_cols c left join all_col_comments m on m.owner=c.owner and m.table_name=c.table_name and m.column_name=c.column_name
		where c.owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and c.table_name=? and ` + userDefined + " order by c.internal_column_id"
	rows, err := conn.Writer().QueryContext(ctx, query, owner, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := []ColumnInfo{}
	for rows.Next() {
		var c ColumnInfo
		var nullable, generated, hidden, auto string
		var comment, collation, def sql.NullString
		if err := rows.Scan(&c.Name, &c.TypeName, &nullable, &def, &generated, &hidden, &c.Precision, &c.Scale, &c.Length, &comment, &auto, &collation); err != nil {
			return nil, err
		}
		c.Nullable, c.AutoIncrement, c.Invisible = nullable == "Y", auto == "YES", hidden == "YES"
		c.Collation, c.Comment = collation.String, comment.String
		if def.Valid && def.String != "" {
			value := strings.TrimSpace(def.String)
			if generated == "YES" {
				c.Generation = &value
			} else {
				c.Default = &value
			}
		}
		c.Type = c.TypeName
		if c.TypeName == "number" {
			if c.Scale > 0 {
				c.Type = "decimal"
			} else if c.Scale == 0 {
				switch c.Precision {
				case 19:
					c.Type = "bigint"
				case 10:
					c.Type = "int"
				case 5:
					c.Type = "smallint"
				case 1:
					c.Type = "boolean"
				}
			}
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}
func (s Schema) HasColumn(ctx context.Context, table, column string) (bool, error) {
	cols, err := s.Columns(ctx, table)
	if err != nil {
		return false, err
	}
	for _, c := range cols {
		if strings.EqualFold(c.Name, column) {
			return true, nil
		}
	}
	return false, nil
}

// Indexes keeps multi-column keys in position order. Match the owner of
// both the table and the index. Some older releases omit INDEX_OWNER.
func (s Schema) Indexes(ctx context.Context, table string) ([]IndexInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	owner, name := s.cfg.physical(table)
	query := `with idx as (
		select owner,index_name,table_owner,table_name,index_type,uniqueness,count(*) over (partition by index_name) num_names
		from all_indexes where table_owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and table_name=?)
		select lower(a.owner),lower(a.index_name),lower(i.column_name),e.column_expression,lower(i.descend),
		lower(a.index_type),a.uniqueness,case when c.constraint_type='P' then 1 else 0 end
		from idx a join all_ind_columns i on i.index_owner=a.owner and i.index_name=a.index_name
		and i.table_owner=a.table_owner and i.table_name=a.table_name
		left join all_ind_expressions e on e.index_owner=i.index_owner and e.index_name=i.index_name
		and e.table_owner=i.table_owner and e.table_name=i.table_name and e.column_position=i.column_position
		left join (select owner,table_name,index_owner,index_name,constraint_type from user_constraints where constraint_type='P'
		union all select owner,table_name,index_owner,index_name,constraint_type from all_constraints where constraint_type='P' and owner<>user) c
		on c.owner=a.table_owner and c.table_name=a.table_name and c.index_name=a.index_name
		and (c.index_owner=a.owner or (c.index_owner is null and a.num_names=1))
		where a.index_type<>'LOB' order by a.owner,a.index_name,i.column_position`
	rows, err := conn.Writer().QueryContext(ctx, query, owner, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []IndexInfo{}
	for rows.Next() {
		var index IndexInfo
		var column, direction, unique string
		var expression sql.NullString
		var primary int
		if err := rows.Scan(&index.Owner, &index.Name, &column, &expression, &direction, &index.Type, &unique, &primary); err != nil {
			return nil, err
		}
		index.Unique, index.Primary = unique == "UNIQUE", primary == 1
		if len(result) == 0 || result[len(result)-1].Name != index.Name || result[len(result)-1].Owner != index.Owner {
			result = append(result, index)
		}
		last := &result[len(result)-1]
		if expression.Valid && expression.String != "" {
			column = expression.String
		}
		last.Columns = append(last.Columns, column)
		last.Directions = append(last.Directions, direction)
	}
	return result, rows.Err()
}

func (s Schema) ForeignKeys(ctx context.Context, table string) ([]db.ForeignKeyInfo, error) {
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	owner, name := s.cfg.physical(table)
	rows, err := conn.Writer().QueryContext(ctx, `select lower(c.constraint_name),lower(l.column_name),lower(c.r_owner),
		lower(r.table_name),lower(r.column_name),lower(c.delete_rule)
		from all_constraints c join all_cons_columns l on l.owner=c.owner and l.constraint_name=c.constraint_name
		join all_cons_columns r on r.owner=c.r_owner and r.constraint_name=c.r_constraint_name and r.position=l.position
		where c.constraint_type='R' and c.owner=nvl(?,sys_context('USERENV','CURRENT_SCHEMA')) and c.table_name=?
		order by c.constraint_name,l.position`, owner, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []db.ForeignKeyInfo{}
	for rows.Next() {
		k := db.ForeignKeyInfo{OnUpdate: "no action"}
		var local, ref string
		if err := rows.Scan(&k.Name, &local, &k.ForeignSchema, &k.ForeignTable, &ref, &k.OnDelete); err != nil {
			return nil, err
		}
		if len(keys) == 0 || keys[len(keys)-1].Name != k.Name {
			keys = append(keys, k)
		}
		last := &keys[len(keys)-1]
		last.Columns = append(last.Columns, local)
		last.ForeignColumns = append(last.ForeignColumns, ref)
	}
	return keys, rows.Err()
}

// WithoutForeignKeys temporarily disables the login user's enabled foreign
// keys and attempts to restore exactly those constraints even after a failure.
// When a table prefix is configured, only matching child tables are changed.
func (s Schema) WithoutForeignKeys(ctx context.Context, fn func(context.Context) error) (err error) {
	conn, err := database(ctx)
	if err != nil {
		return err
	}
	if conn.InTransaction() {
		return errors.New("oracle: cannot change constraints inside a transaction")
	}
	if fn == nil {
		return errors.New("oracle: missing callback for WithoutForeignKeys")
	}
	var user, current string
	if err := conn.Writer().QueryRowContext(ctx, "select user, sys_context('USERENV','CURRENT_SCHEMA') from dual").Scan(&user, &current); err != nil {
		return err
	}
	if !s.ownsSchema(user, current) {
		return errors.New("oracle: changing constraints requires the login's own application schema")
	}
	type key struct{ TableName, ConstraintName, Validated string }
	keys, err := conn.Writer().Select[key](ctx, "select table_name,constraint_name,validated from user_constraints where constraint_type='R' and status='ENABLED' order by table_name,constraint_name")
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !strings.HasPrefix(k.TableName, strings.ToUpper(s.cfg.Prefix)) {
			continue
		}
		alter := "alter table " + dictionaryObject(user, k.TableName)
		constraint := " constraint " + dictionaryName(k.ConstraintName)
		if err = executeDDL(ctx, alter+" disable"+constraint); err != nil {
			return err
		}
		mode := " enable"
		if k.Validated != "VALIDATED" {
			mode += " novalidate"
		}
		defer func() { err = errors.Join(err, executeDDL(context.WithoutCancel(ctx), alter+mode+constraint)) }()
	}
	return fn(ctx)
}
