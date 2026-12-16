package oracle

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"

	"go.laravel.com/db"
)

func routine(name string, args []sql.NamedArg, function bool) (string, []any, error) {
	parts := strings.Split(name, ".")
	if len(parts) > 3 {
		return "", nil, errors.New("oracle: invalid qualified routine name")
	}
	for _, part := range parts {
		if !simpleName.MatchString(part) {
			return "", nil, errors.New("oracle: invalid routine identifier")
		}
	}
	seen := map[string]bool{"RESULT": function}
	var names []string
	var binds []any
	for _, arg := range args {
		key := strings.ToUpper(arg.Name)
		if !simpleName.MatchString(arg.Name) || seen[key] {
			return "", nil, errors.New("oracle: invalid or repeated bind name")
		}
		seen[key] = true
		names = append(names, ":"+arg.Name)
		binds = append(binds, arg)
	}
	prefix, sep := "begin ", ","
	if function {
		prefix, sep = "begin :result := ", ", "
	}
	return prefix + name + "(" + strings.Join(names, sep) + "); end;", binds, nil
}

// ProcedureSQL compiles an ordered list of named placeholders. Arguments
// remain positional in the PL/SQL invocation, as in executeProcedure.
func ProcedureSQL(name string, args ...sql.NamedArg) (string, error) {
	query, _, err := routine(name, args, false)
	return query, err
}

// Call executes a stored procedure. Bind output parameters with sql.Out.
func Call(ctx context.Context, name string, args ...sql.NamedArg) error {
	query, values, err := routine(name, args, false)
	if err != nil {
		return err
	}
	conn, err := database(ctx)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, query, values...)
	return err
}

func Function[T any](ctx context.Context, name string, args ...sql.NamedArg) (T, error) {
	var result T
	query, values, err := routine(name, args, true)
	if err != nil {
		return result, err
	}
	conn, err := database(ctx)
	if err != nil {
		return result, err
	}
	values = append([]any{sql.Named("result", sql.Out{Dest: &result})}, values...)
	_, err = conn.ExecContext(ctx, query, values...)
	return result, err
}

// CallCursor appends an OUT SYS_REFCURSOR and consumes it before the
// statement or its session can be returned to the pool.
func CallCursor(ctx context.Context, name string, args ...sql.NamedArg) ([]Row, error) {
	var cursor driver.Rows
	params := append(slices.Clip(args), sql.Named("cursor", sql.Out{Dest: &cursor}))
	query, values, err := routine(name, params, false)
	if err != nil {
		return nil, err
	}
	conn, err := database(ctx)
	if err != nil {
		return nil, err
	}
	read := func(ctx context.Context) ([]Row, error) {
		stmt, err := db.From(ctx).PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()
		if _, err = stmt.ExecContext(ctx, values...); err != nil {
			return nil, err
		}
		if cursor == nil {
			return nil, errors.New("oracle: procedure returned a nil cursor")
		}
		defer cursor.Close()
		columns := cursor.Columns()
		data := make([]driver.Value, len(columns))
		rows := []Row{}
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			err := cursor.Next(data)
			if errors.Is(err, io.EOF) {
				return rows, nil
			}
			if err != nil {
				return nil, err
			}
			row := make(Row, len(columns))
			for i, col := range columns {
				v := data[i]
				if b, ok := v.([]byte); ok {
					v = slices.Clone(b)
				}
				row[strings.ToLower(col)] = v
			}
			rows = append(rows, row)
		}
	}
	if conn.InTransaction() {
		return read(ctx)
	}
	return db.TransactionValue(ctx, read)
}
