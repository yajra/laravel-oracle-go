package oracle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/db"
)

// Values uses the framework's type. Map keys are sorted to make both the
// SQL and the binding order deterministic, including across a batch.
type Values = db.Values

// Laravel's optional form values distinguish an omitted assignment from a
// submitted NULL or zero. Clone only when there is something to unwrap.
func resolveValues(row Values) Values {
	var result Values
	for name, value := range row {
		optional, ok := value.(interface{ OptionalValue() (any, bool) })
		if !ok {
			continue
		}
		if result == nil {
			result = maps.Clone(row)
		}
		if v := reflect.ValueOf(value); v.Kind() == reflect.Pointer && v.IsNil() {
			delete(result, name)
		} else if inner, present := optional.OptionalValue(); present {
			result[name] = inner
		} else {
			delete(result, name)
		}
	}
	if result == nil {
		return row
	}
	return result
}

func bind(value any) fragment {
	switch v := value.(type) {
	case db.Expr:
		return expr(v.SQL, v.Args...)
	case io.Reader:
		return expr("?", streamInput(v))
	case bool:
		return expr("?", boolInt(v))
	}
	return expr("?", value)
}

func quoted(names []string) string {
	cols := make([]string, len(names))
	for i, name := range names {
		cols[i] = quote(name)
	}
	return strings.Join(cols, ", ")
}

func (q Query) target() error {
	if q.err != nil {
		return q.err
	}
	if q.table == "" || q.source.sql != q.cfg.tableName(q.table) || len(q.unions) > 0 {
		return errors.New("oracle: write requires a base table")
	}
	return nil
}

// Determine UNION ALL types before emitting any row. A NULL may precede
// the first BLOB and must keep its original bind position.
func prepareBatch(rows []Values) ([]Values, map[string]string) {
	types := make(map[string]string)
	prepared := make([]Values, len(rows))
	for i, row := range rows {
		row = resolveValues(row)
		prepared[i] = row
		copied := false
		for k, value := range row {
			if r, ok := value.(io.Reader); ok {
				if !copied {
					prepared[i] = maps.Clone(row)
					copied = true
				}
				value = streamInput(r)
				prepared[i][k] = value
			}
			if input, ok := value.(lobInput); ok {
				if input.clob {
					types[k] = "to_clob(?)"
				} else {
					types[k] = "to_blob(?)"
				}
			}
		}
	}
	return prepared, types
}

func (q Query) batch(rows []Values, merge bool) ([]string, fragment, error) {
	if err := q.target(); err != nil {
		return nil, fragment{}, err
	}
	if len(rows) == 0 {
		return nil, fragment{}, errors.New("oracle: empty batch or row")
	}
	var keys []string
	var parts []fragment
	var types map[string]string
	if len(rows) > 1 {
		rows, types = prepareBatch(rows)
	} else {
		rows = []Values{resolveValues(rows[0])}
	}
	for i, row := range rows {
		if i == 0 {
			if len(row) == 0 {
				return nil, fragment{}, errors.New("oracle: empty batch or row")
			}
			keys = slices.Sorted(maps.Keys(row))
		}
		if len(row) != len(keys) {
			return nil, fragment{}, fmt.Errorf("oracle: different columns in row %d", i)
		}
		var items []fragment
		for _, k := range keys {
			value, ok := row[k]
			if !ok {
				return nil, fragment{}, fmt.Errorf("oracle: missing %q in row %d", k, i)
			}
			item := bind(value)
			if value == nil && types[k] != "" {
				item.sql = types[k]
			}
			if merge {
				item.sql += " as " + quote(k)
			}
			items = append(items, item)
		}
		part := combine(items, ", ")
		if merge || len(rows) > 1 {
			part.sql = "select " + part.sql + " from dual"
		} else {
			part.sql = "values (" + part.sql + ")"
		}
		parts = append(parts, part)
	}
	return keys, combine(parts, " union all "), nil
}

func (q Query) InsertSQL(rows ...Values) (string, []any, error) {
	keys, src, err := q.batch(rows, false)
	if err != nil {
		return "", nil, err
	}
	return "insert into " + q.source.sql + " (" + quoted(keys) + ") " + src.sql, src.args, nil
}

func (q Query) Insert(ctx context.Context, rows ...Values) error {
	if len(rows) == 0 {
		return q.err
	}
	query, args, err := q.InsertSQL(rows...)
	if err != nil {
		return err
	}
	_, err = execute(ctx, query, args)
	return err
}

func (q Query) InsertUsing(ctx context.Context, columns []string, sub Query) (int64, error) {
	if err := q.target(); err != nil {
		return 0, err
	}
	query, args, err := sub.ToSQL()
	if err != nil {
		return 0, err
	}
	target := q.source.sql
	if len(columns) > 0 {
		target += " (" + quoted(columns) + ")"
	}
	return execute(ctx, "insert into "+target+" "+query, args)
}

// InsertGetID returns the generated number on the same statement, including
// for trigger-backed tables. Supply a key name for a column other than id.
func (q Query) InsertGetID(ctx context.Context, row Values, key ...string) (int64, error) {
	if err := q.target(); err != nil {
		return 0, err
	}
	col := "id"
	if len(key) > 1 {
		return 0, errors.New("oracle: only one generated key is supported")
	}
	if len(key) == 1 && key[0] != "" {
		col = key[0]
	}
	row = resolveValues(row)
	if len(row) == 0 {
		row = Values{col: db.Raw("DEFAULT")}
	}
	query, args, err := q.InsertSQL(row)
	if err != nil {
		return 0, err
	}
	var id int64
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	_, err = conn.ExecContext(ctx, query+" returning "+quote(col)+" into ?", append(args, sql.Out{Dest: &id})...)
	return id, err
}

// UpsertSQL uses MERGE. A nil update list writes every non-key column.
// An empty, non-nil list ignores matches. Oracle forbids updating an ON key.
func (q Query) UpsertSQL(rows []Values, unique, update []string) (string, []any, error) {
	keys, src, err := q.batch(rows, true)
	if err != nil {
		return "", nil, err
	}
	if len(unique) == 0 {
		return "", nil, errors.New("oracle: MERGE needs at least one match column")
	}
	source := quote(q.cfg.Prefix + "laravel_source")
	target := quote(q.cfg.Prefix + qualifier(q.table))
	var matches, sets, values []string
	for _, name := range unique {
		if !slices.Contains(keys, name) {
			return "", nil, fmt.Errorf("oracle: missing match column %q", name)
		}
		matches = append(matches, source+"."+quote(name)+" = "+target+"."+quote(name))
	}
	if update == nil {
		update = keys
	}
	for _, name := range update {
		if slices.Contains(unique, name) {
			continue
		}
		if !slices.Contains(keys, name) {
			return "", nil, fmt.Errorf("oracle: missing update column %q", name)
		}
		sets = append(sets, quote(name)+" = "+source+"."+quote(name))
	}
	for _, k := range keys {
		values = append(values, source+"."+quote(k))
	}
	sql := "merge into " + q.source.sql + " using (" + src.sql + ") " + source + " on (" + strings.Join(matches, " and ") + ") "
	if len(sets) > 0 {
		sql += "when matched then update set " + strings.Join(sets, ", ") + " "
	}
	sql += "when not matched then insert (" + quoted(keys) + ") values (" + strings.Join(values, ", ") + ")"
	return sql, src.args, nil
}

func (q Query) Upsert(ctx context.Context, rows []Values, unique, update []string) (int64, error) {
	if len(rows) == 0 {
		return 0, q.err
	}
	query, args, err := q.UpsertSQL(rows, unique, update)
	if err != nil {
		return 0, err
	}
	return execute(ctx, query, args)
}
func (q Query) InsertOrIgnoreSQL(rows ...Values) (string, []any, error) {
	var keys []string
	if len(rows) > 0 {
		rows = slices.Clone(rows)
		rows[0] = resolveValues(rows[0])
		keys = slices.Sorted(maps.Keys(rows[0]))
	}
	if strings.EqualFold(q.table, "cache") {
		keys = []string{"key"}
	}
	return q.UpsertSQL(rows, keys, []string{})
}
func (q Query) InsertOrIgnore(ctx context.Context, rows ...Values) (int64, error) {
	if len(rows) == 0 {
		return 0, q.err
	}
	query, args, err := q.InsertOrIgnoreSQL(rows...)
	if err != nil {
		return 0, err
	}
	return execute(ctx, query, args)
}

func (q Query) assignments(changes Values) (fragment, error) {
	if len(changes) == 0 {
		return fragment{}, errors.New("oracle: empty update")
	}
	var parts []fragment
	seen := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		name, path, jsonField := strings.Cut(key, "->")
		col := quote(name[strings.LastIndexByte(name, '.')+1:])
		if seen[col] {
			return fragment{}, fmt.Errorf("oracle: only one assignment per column is supported for %s", col)
		}
		seen[col] = true
		value := changes[key]
		v := bind(value)
		if jsonField {
			q.require(19, "JSON path updates")
			_, selector := q.jsonPath("x->"+path, false)
			if q.err != nil {
				return fragment{}, q.err
			}
			switch value.(type) {
			case string, db.Expr:
			default:
				b, err := json.Marshal(value)
				if err != nil {
					return fragment{}, err
				}
				v = expr("? FORMAT JSON", string(b))
			}
			v.sql = "json_transform(" + col + ", SET " + literal(selector) + " = " + v.sql + ")"
		}
		v.sql = col + " = " + v.sql
		parts = append(parts, v)
	}
	return combine(parts, ", "), nil
}

func (q Query) UpdateSQL(changes Values) (string, []any, error) {
	if err := q.target(); err != nil {
		return "", nil, err
	}
	set, err := q.assignments(resolveValues(changes))
	if err != nil {
		return "", nil, err
	}
	query := "update " + q.source.sql + " set " + set.sql
	if len(q.joins) > 0 {
		sub, args, err := q.Select(qualifier(q.table) + ".rowid").ToSQL()
		if err != nil {
			return "", nil, err
		}
		return query + " where \"ROWID\" in (" + sub + ")", append(set.args, args...), nil
	}
	if len(q.wheres) > 0 {
		where := combine(q.wheres, " ")
		query += " where " + where.sql
		set.args = append(set.args, where.args...)
	}
	return query, set.args, nil
}
func (q Query) Update(ctx context.Context, changes Values) (int64, error) {
	changes = resolveValues(changes)
	if len(changes) == 0 {
		return 0, q.err
	}
	query, args, err := q.UpdateSQL(changes)
	if err != nil {
		return 0, err
	}
	return execute(ctx, query, args)
}
func (q Query) Increment[N db.Number](ctx context.Context, column string, by N) (int64, error) {
	return q.Update(ctx, Values{column: db.Raw(q.cfg.column(column)+" + ?", by)})
}

func (q Query) Decrement[N db.Number](ctx context.Context, column string, by N) (int64, error) {
	return q.Update(ctx, Values{column: db.Raw(q.cfg.column(column)+" - ?", by)})
}

// IncrementEach adds all amounts in one UPDATE, together with optional
// extra assignments such as an updated timestamp.
func (q Query) IncrementEach[N db.Number](ctx context.Context, amounts map[string]N, extra Values) (int64, error) {
	return adjust(ctx, q, amounts, extra, " + ?")
}

func (q Query) DecrementEach[N db.Number](ctx context.Context, amounts map[string]N, extra Values) (int64, error) {
	return adjust(ctx, q, amounts, extra, " - ?")
}

func adjust[N db.Number](ctx context.Context, q Query, amounts map[string]N, extra Values, op string) (int64, error) {
	if len(amounts) == 0 {
		return 0, errors.New("oracle: specify at least one amount")
	}
	changes := make(Values, len(extra)+len(amounts))
	maps.Copy(changes, resolveValues(extra))
	for column, amount := range amounts {
		if _, duplicate := changes[column]; duplicate {
			return 0, errors.New("oracle: amount and extra assignment target the same column")
		}
		changes[column] = db.Raw(q.cfg.column(column)+op, amount)
	}
	return q.Update(ctx, changes)
}

// UpdateFrom copies values from joined rows using the target ROWID.
// Source column expressions should be passed as db.Raw with trusted names.
func (q Query) UpdateFrom(ctx context.Context, changes Values) (int64, error) {
	if len(q.joins) == 0 {
		return q.Update(ctx, changes)
	}
	if err := q.target(); err != nil {
		return 0, err
	}
	changes = resolveValues(changes)
	if len(changes) == 0 {
		return 0, nil
	}
	target := quote(q.cfg.Prefix + qualifier(q.table))
	sub := q.Select().SelectRaw(target + ".rowid as \"LARAVEL_ROWID\"")
	var assignments []string
	for i, k := range slices.Sorted(maps.Keys(changes)) {
		alias := fmt.Sprintf("v%d", i)
		v := bind(changes[k])
		sub = sub.SelectRaw(v.sql+" as "+alias, v.args...)
		assignments = append(assignments, quote(k)+" = src."+alias)
	}
	query, args, err := sub.ToSQL()
	if err != nil {
		return 0, err
	}
	return execute(ctx, "merge into "+q.source.sql+" using ("+query+") src on (src.laravel_rowid = "+target+".rowid) when matched then update set "+strings.Join(assignments, ", "), args)
}

func (q Query) Delete(ctx context.Context) (int64, error) {
	if err := q.target(); err != nil {
		return 0, err
	}
	target := q.fromWhere()
	if len(q.joins) > 0 {
		return execute(ctx, "delete (select * from "+target.sql+")", target.args)
	}
	return execute(ctx, "delete from "+target.sql, target.args)
}
func (q Query) Truncate(ctx context.Context, cascade bool) error {
	if err := q.target(); err != nil {
		return err
	}
	sql := "truncate table " + q.source.sql
	if cascade && level(q.cfg.ServerVersion) >= 1200 {
		sql += " cascade"
	}
	return executeDDL(ctx, sql)
}
func execute(ctx context.Context, sql string, args []any) (int64, error) {
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	result, err := conn.ExecContext(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// Oracle commits implicitly around DDL. Reject it inside an active
// transaction before the database can commit the caller's work.
func executeDDL(ctx context.Context, stmt string) error {
	conn, err := database(ctx)
	if err != nil {
		return err
	}
	if conn.InTransaction() {
		return errors.New("oracle: DDL would implicitly commit the active transaction")
	}
	_, err = conn.ExecContext(ctx, stmt)
	return err
}
