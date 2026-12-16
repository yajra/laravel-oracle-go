package oracle

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/validation"
)

// PresenceRule checks the writer without changing any session's NLS settings.
type PresenceRule struct {
	table, column, rule, message string
	filters                      []func(Query) Query
}

var _ validation.Rule = PresenceRule{}

// Unique rejects a value already present in the table. Back the check with
// an appropriate unique index to protect against concurrent writes.
func Unique(table, column string) PresenceRule {
	return PresenceRule{table: table, column: column, rule: "unique"}
}

// Exists requires a matching row for a scalar or for every member of a list.
func Exists(table, column string) PresenceRule {
	return PresenceRule{table: table, column: column, rule: "exists"}
}

// Ignore excludes the given primary key. The optional column defaults to id.
func (r PresenceRule) Ignore(id any, column ...string) PresenceRule {
	v := reflect.ValueOf(id)
	if id == nil || (v.Kind() == reflect.Pointer && v.IsNil()) {
		return r
	}
	key := "id"
	if len(column) > 0 {
		key = column[0]
	}
	return r.WhereGroup(func(q Query) Query { return q.Where(key, "<>", id) })
}

func (r PresenceRule) Where(column string, value any) PresenceRule {
	return r.WhereGroup(func(q Query) Query {
		if reflect.ValueOf(value).Kind() == reflect.String {
			return q.WhereFold(column, value)
		}
		return q.WhereEq(column, value)
	})
}

// WhereGroup scopes OR conditions to the supplied filter.
func (r PresenceRule) WhereGroup(filter func(Query) Query) PresenceRule {
	r.filters = add(r.filters, filter)
	return r
}

func (r PresenceRule) Message(message string) PresenceRule {
	r.message = message
	return r
}

// Validate implements validation.Rule. Return query errors to the caller
// instead of reporting an unavailable database as a validation failure.
func (r PresenceRule) Validate(ctx context.Context, field validation.Field) error {
	failure := &validation.Failure{Rule: r.rule, Message: r.message}
	value, bound := field.Bound()
	if !bound {
		value = field.Value
	}
	v := reflect.ValueOf(value)
	list := v.Kind() == reflect.Slice || v.Kind() == reflect.Array
	if list && r.rule == "unique" {
		return failure
	}
	values := []any{value}
	if list {
		var err error
		values, err = elements(value)
		if err != nil {
			return failure
		}
		if len(values) == 0 {
			return nil
		}
	}
	seen := make(map[string]struct{}, len(values))
	for _, x := range values {
		num := reflect.ValueOf(x)
		switch num.Kind() {
		case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			if num.Uint() > math.MaxInt64 {
				return failure
			}
		case reflect.Float32, reflect.Float64:
			if math.IsNaN(num.Float()) || math.IsInf(num.Float(), 0) {
				return failure
			}
		default:
			return failure
		}
		seen[strings.ToUpper(fmt.Sprint(x))] = struct{}{}
	}

	q := From(ctx).Table(r.table)
	for _, filter := range r.filters {
		q = q.WhereGroup(filter)
	}
	ctx = db.Writer(ctx)
	if !list {
		found, err := q.WhereFold(r.column, value).Exists(ctx)
		if err != nil || found == (r.rule == "exists") {
			return err
		}
		return failure
	}

	// Count distinct matches so duplicate rows cannot hide a missing input.
	col := "upper(" + q.field(r.column) + ")"
	q = q.SelectRaw(col).Distinct()
	var groups []string
	for chunk := range slices.Chunk(values, 1000) {
		args := strings.TrimSuffix(strings.Repeat("upper(?), ", len(chunk)), ", ")
		groups = append(groups, col+" in ("+args+")")
	}
	count, err := q.WhereRaw("("+strings.Join(groups, " or ")+")", values...).Count(ctx)
	if err != nil || count >= len(seen) {
		return err
	}
	return failure
}
