package oracle

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
)

func database(ctx context.Context) (*db.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn := db.From(ctx)
	if conn.Dialect() != Dialect {
		return nil, errors.New("oracle: context does not carry an Oracle connection")
	}
	return conn, nil
}

type helperKey struct{}

func (p selectPlan) context(ctx context.Context) context.Context {
	if p.helper != noHelper {
		return context.WithValue(ctx, helperKey{}, p.helper)
	}
	return ctx
}

// Get scans all results into structs (using db tags) or scalar values.
func (q Query) Get[T any](ctx context.Context) ([]T, error) {
	stmt, err := q.compileSelect()
	if err != nil {
		return nil, err
	}
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	if plan := readerPlanFor[T](); plan != nil {
		rows := reflect.New(reflect.SliceOf(plan.target))
		if err := conn.SelectInto(stmt.context(ctx), rows.Interface(), stmt.sql, stmt.args...); err != nil {
			return nil, err
		}
		items := make([]T, rows.Elem().Len())
		for i := range items {
			plan.assign(reflect.ValueOf(&items[i]).Elem(), rows.Elem().Index(i))
		}
		return items, nil
	}
	return conn.Select[T](stmt.context(ctx), stmt.sql, stmt.args...)
}

func (q Query) First[T any](ctx context.Context) (T, error) {
	var zero T
	stmt, err := q.Limit(1).compileSelect()
	if err != nil {
		return zero, err
	}
	conn, err := database(ctx)
	if err != nil {
		return zero, err
	}
	if plan := readerPlanFor[T](); plan != nil {
		row := reflect.New(plan.target)
		if err := conn.SelectOneInto(stmt.context(ctx), row.Interface(), stmt.sql, stmt.args...); err != nil {
			return zero, err
		}
		var result T
		plan.assign(reflect.ValueOf(&result).Elem(), row.Elem())
		return result, nil
	}
	return conn.SelectOne[T](stmt.context(ctx), stmt.sql, stmt.args...)
}
func (q Query) Find[T any](ctx context.Context, id any) (T, error) {
	return q.WhereEq("id", id).First[T](ctx)
}
func (q Query) Pluck[T any](ctx context.Context, column string) ([]T, error) {
	return q.Select(column).Get[T](ctx)
}

func (q Query) Count(ctx context.Context) (int, error) {
	q.lock = ""
	if q.partition == "" && q.limit == nil && q.offset == nil {
		q.orders = nil
	}
	sql, args, err := q.ToSQL()
	if err != nil {
		return 0, err
	}
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	return conn.SelectOne[int](ctx, "select count(*) from ("+sql+")", args...)
}

// CountDistinct counts non-null values for one column, or distinct
// combinations of columns using a derived table for Oracle.
func (q Query) CountDistinct(ctx context.Context, columns ...string) (int, error) {
	switch len(columns) {
	case 0:
		return 0, errors.New("oracle: CountDistinct requires column names")
	case 1:
		return aggregate[int](ctx, q, "count(distinct %s)", columns[0])
	default:
		return q.Select(columns...).Distinct().Count(ctx)
	}
}

func (q Query) Sum[T any](ctx context.Context, column string) (T, error) {
	return aggregate[T](ctx, q, "coalesce(sum(%s), 0)", column)
}
func (q Query) Avg[T any](ctx context.Context, column string) (T, error) {
	return aggregate[T](ctx, q, "avg(%s)", column)
}
func (q Query) Min[T any](ctx context.Context, column string) (T, error) {
	return aggregate[T](ctx, q, "min(%s)", column)
}
func (q Query) Max[T any](ctx context.Context, column string) (T, error) {
	return aggregate[T](ctx, q, "max(%s)", column)
}

func aggregate[T any](ctx context.Context, q Query, fn, column string) (T, error) {
	var zero T
	if column == "" || column == "*" {
		return zero, errors.New("oracle: aggregate needs a single column")
	}
	q.lock = ""
	if q.partition == "" && q.offset == nil && q.limit == nil {
		q.orders = nil
	}
	field := q.field(column)
	// Preserve the rows of a paginated, grouped, distinct or compound
	// query. A qualified source column is unqualified on the derived table.
	if q.distinct || len(q.unions)+len(q.groups)+len(q.havings) > 0 || q.partition != "" || q.offset != nil || q.limit != nil {
		if len(q.unions) == 0 && (!q.distinct || len(q.columns) == 0) && len(q.groups)+len(q.havings) == 0 {
			q = q.Select(column + " as laravel_value")
			column = "laravel_value"
		}
		q = q.cfg.FromSub(q, "laravel_aggregate")
		field = q.field(columnLabel(column))
	}
	query, args, err := q.Select().SelectRaw(fmt.Sprintf(fn, field)).ToSQL()
	if err != nil {
		return zero, err
	}
	conn, err := database(ctx)
	if err != nil {
		return zero, err
	}
	return conn.SelectOne[T](ctx, query, args...)
}

func (q Query) Exists(ctx context.Context) (bool, error) {
	q.lock = ""
	if q.partition == "" && q.limit == nil && q.offset == nil {
		q.orders = nil
	}
	// Projecting 1 into just the left side changes UNION column types.
	// Keep the whole query intact when grouping or pagination affects it.
	if len(q.unions) == 0 && !q.distinct && len(q.groups) == 0 && len(q.havings) == 0 && q.partition == "" && q.offset == nil {
		q = q.Select().SelectRaw("1")
	}
	sql, args, err := q.ToSQL()
	if err != nil {
		return false, err
	}
	conn, err := database(ctx)
	if err != nil {
		return false, err
	}
	n, err := conn.SelectOne[int](ctx, "select case when exists (select 1 from ("+sql+")) then 1 else 0 end from dual", args...)
	return n == 1, err
}

func (q Query) Paginate[T any](ctx context.Context, page pagination.Page) (*pagination.Paginator[T], error) {
	if q.partition != "" {
		return nil, errors.New("oracle: paginate a group limit using FromSub")
	}
	q.limit, q.offset = nil, nil
	total, err := q.Count(ctx)
	if err != nil {
		return nil, err
	}
	items := []T{}
	if offset := page.Offset(); offset < total {
		items, err = q.Offset(offset).Limit(max(page.Size, 1)).Get[T](ctx)
		if err != nil {
			return nil, err
		}
	}
	return pagination.New(items, total, page), nil
}
func (q Query) SimplePaginate[T any](ctx context.Context, page pagination.Page) (*pagination.SimplePaginator[T], error) {
	items, err := q.Offset(page.Offset()).Limit(max(page.Size, 1) + 1).Get[T](ctx)
	if err != nil {
		return nil, err
	}
	return pagination.NewSimple(items, page), nil
}

// Row preserves database/sql values with the lower-case labels of Laravel OCI8.
type Row map[string]any

func scanRows(rows *sql.Rows, yield func(Row, error) bool) {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		yield(nil, err)
		return
	}
	values := make([]any, len(cols))
	targets := make([]any, len(cols))
	for i := range cols {
		cols[i] = strings.ToLower(cols[i])
		targets[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			yield(nil, err)
			return
		}
		row := make(Row, len(cols))
		for i, k := range cols {
			row[k] = values[i]
		}
		if !yield(row, nil) {
			return
		}
	}
	if err := rows.Err(); err != nil {
		yield(nil, err)
	}
}

// Cursor closes its rows on early termination. Laravel buffers transaction
// results so callers can safely issue another operation from the loop.
func (q Query) Cursor(ctx context.Context) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		stmt, err := q.compileSelect()
		if err != nil {
			yield(nil, err)
			return
		}
		conn, err := database(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		rows, err := conn.QueryContext(stmt.context(ctx), stmt.sql, stmt.args...)
		if err != nil {
			yield(nil, err)
			return
		}
		scanRows(rows, yield)
	}
}
func (q Query) Rows(ctx context.Context) ([]Row, error) {
	result := []Row{}
	for row, err := range q.Cursor(ctx) {
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, nil
}
