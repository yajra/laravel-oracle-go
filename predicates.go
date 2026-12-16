package oracle

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (q *Query) operator(op string) string {
	switch op = strings.ToLower(strings.TrimSpace(op)); op {
	case "=", ">", "<", "!=", ">=", "<=", "<>", "like", "not like":
		return op
	}
	q.fail(fmt.Errorf("oracle: unsupported comparison operator %q", op))
	return ""
}

func (q Query) predicate(boolean, sql string, args ...any) Query {
	if len(q.wheres) > 0 {
		sql = boolean + " " + sql
	}
	q.wheres = add(q.wheres, expr(sql, args...))
	return q
}

func (q Query) WhereRaw(sql string, args ...any) Query     { return q.predicate("and", sql, args...) }
func (q Query) OrWhereRaw(sql string, args ...any) Query   { return q.predicate("or", sql, args...) }
func (q Query) Where(column, op string, value any) Query   { return q.compare("and", column, op, value) }
func (q Query) OrWhere(column, op string, value any) Query { return q.compare("or", column, op, value) }
func (q Query) WhereEq(column string, value any) Query     { return q.Where(column, "=", value) }
func (q Query) WhereNull(column string) Query              { return q.Where(column, "=", nil) }
func (q Query) WhereNotNull(column string) Query           { return q.Where(column, "<>", nil) }
func (q Query) WhereNullSafeEquals(column string, value any) Query {
	f := q.field(column)
	return q.WhereRaw("DECODE("+f+", ?, 1, 0) = 1", value)
}
func (q Query) WhereColumn(left, op, right string) Query {
	sql := q.field(left) + " " + q.operator(op) + " " + q.field(right)
	return q.WhereRaw(sql)
}
func (q Query) WhereBetween[C string | Query](column C, low, high any) Query {
	return q.between(column, "between", low, high)
}
func (q Query) WhereNotBetween[C string | Query](column C, low, high any) Query {
	return q.between(column, "not between", low, high)
}
func (q Query) between(column any, op string, low, high any) Query {
	if sub, ok := column.(Query); ok {
		sql, args, err := sub.ToSQL()
		q.fail(err)
		return q.WhereRaw("("+sql+") "+op+" ? and ?", append(args, low, high)...)
	}
	field := q.field(column.(string))
	return q.WhereRaw(field+" "+op+" ? and ?", low, high)
}
func (q Query) compare(boolean, column, op string, value any) Query {
	field := q.field(column)
	op = strings.ToLower(strings.TrimSpace(op))
	switch op {
	case "regexp", "rlike", "not regexp", "not rlike", "~", "~*", "!~", "!~*":
		sql := "REGEXP_LIKE(" + field + ", ?"
		if strings.Contains(op, "~") {
			if strings.HasSuffix(op, "*") {
				sql += ", 'i'"
			} else {
				sql += ", 'c'"
			}
		}
		if strings.HasPrefix(op, "not ") || strings.HasPrefix(op, "!") {
			sql = "not " + sql
		}
		return q.predicate(boolean, sql+")", value)
	}
	op = q.operator(op)
	if value == nil {
		switch op {
		case "=":
			return q.predicate(boolean, field+" is null")
		case "<>", "!=":
			return q.predicate(boolean, field+" is not null")
		default:
			q.fail(errors.New("oracle: use = or <> to compare NULL"))
		}
	}
	if b, ok := value.(bool); ok {
		if strings.Contains(column, "->") {
			return q.predicate(boolean, field+" "+op+" "+literal(strconv.FormatBool(b)))
		}
		value = boolInt(b)
	}
	return q.predicate(boolean, field+" "+op+" ?", value)
}
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (q Query) WhereGroup(build func(Query) Query) Query   { return q.group("and", build) }
func (q Query) OrWhereGroup(build func(Query) Query) Query { return q.group("or", build) }
func (q Query) group(boolean string, build func(Query) Query) Query {
	sub := build(Query{cfg: q.cfg, fullTextLabel: q.fullTextLabel})
	q.fail(sub.err)
	if len(sub.wheres) == 0 {
		return q
	}
	q.fullTextLabel = sub.fullTextLabel
	part := combine(sub.wheres, " ")
	return q.predicate(boolean, "("+part.sql+")", part.args...)
}
func (q Query) WhereExists(sub Query) Query {
	sql, args, err := sub.ToSQL()
	q.fail(err)
	return q.WhereRaw("exists ("+sql+")", args...)
}

func (q Query) WhereNotExists(sub Query) Query {
	sql, args, err := sub.ToSQL()
	q.fail(err)
	return q.WhereRaw("not exists ("+sql+")", args...)
}

// WhereLike defaults to a case-insensitive comparison. Pass true to use
// the session's ordinary LIKE comparison.
func (q Query) WhereLike(column, pattern string, caseSensitive ...bool) Query {
	return q.like(column, "like", pattern, caseSensitive)
}
func (q Query) WhereNotLike(column, pattern string, caseSensitive ...bool) Query {
	return q.like(column, "not like", pattern, caseSensitive)
}
func (q Query) like(column, op, pattern string, caseSensitive []bool) Query {
	field := q.field(column)
	if len(caseSensitive) > 0 && caseSensitive[0] {
		return q.WhereRaw(field+" "+op+" ?", pattern)
	}
	if level(q.cfg.ServerVersion) >= 1202 {
		return q.WhereRaw(field+" "+op+" ? COLLATE BINARY_CI", pattern)
	}
	return q.WhereRaw("upper("+field+") "+op+" upper(?)", pattern)
}

// WhereFold is a case-insensitive equality comparison for credentials
// and presence checks. It does not change pooled NLS settings.
func (q Query) WhereFold(column string, value any) Query {
	field := q.field(column)
	return q.WhereRaw("upper("+field+") = upper(?)", value)
}
func (q Query) WhereFullText(column, term string) Query {
	q.fullTextLabel++
	field := q.field(column)
	return q.WhereRaw(fmt.Sprintf("CONTAINS(%s, ?, %d) > 0", field, q.fullTextLabel), term)
}

func (q Query) WhereIn(column string, values any) Query      { return q.in("and", column, values, false) }
func (q Query) WhereNotIn(column string, values any) Query   { return q.in("and", column, values, true) }
func (q Query) OrWhereIn(column string, values any) Query    { return q.in("or", column, values, false) }
func (q Query) OrWhereNotIn(column string, values any) Query { return q.in("or", column, values, true) }

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }
func elements(values any) ([]any, error) {
	if values == nil {
		return nil, nil
	}
	v := reflect.ValueOf(values)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return nil, errors.New("oracle: expected an array or slice")
	}
	out := make([]any, v.Len())
	for i := range out {
		value := v.Index(i).Interface()
		if elem := reflect.ValueOf(value); elem.Kind() == reflect.Slice || elem.Kind() == reflect.Array {
			if _, ok := value.([]byte); !ok {
				return nil, errors.New("oracle: nested lists cannot be bound to IN")
			}
		}
		out[i] = value
	}
	return out, nil
}

func (q Query) in(boolean, column string, values any, not bool) Query {
	op, sep, empty := " in ", " or ", "0 = 1"
	if not {
		op, sep, empty = " not in ", " and ", "1 = 1"
	}
	if sub, ok := values.(Query); ok {
		sql, args, err := sub.ToSQL()
		q.fail(err)
		field := q.field(column)
		return q.predicate(boolean, field+op+"("+sql+")", args...)
	}
	args, err := elements(values)
	q.fail(err)
	if len(args) == 0 {
		return q.predicate(boolean, empty)
	}
	field := q.field(column)
	var parts []string
	for part := range slices.Chunk(args, 1000) {
		parts = append(parts, field+op+"("+placeholders(len(part))+")")
	}
	sql := strings.Join(parts, sep)
	if len(parts) > 1 {
		sql = "(" + sql + ")"
	}
	return q.predicate(boolean, sql, args...)
}

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// WhereIntegerInRaw inlines only decimal integers. This avoids spending a
// bind slot per value and splits long lists at Oracle's legacy 1,000 limit.
func (q Query) WhereIntegerInRaw[I integer](column string, values []I) Query {
	return integerList(q, column, values, false)
}
func (q Query) WhereIntegerNotInRaw[I integer](column string, values []I) Query {
	return integerList(q, column, values, true)
}

func integerList[I integer](q Query, column string, values []I, not bool) Query {
	op, sep, empty := " in (", " or ", "0 = 1"
	if not {
		op, sep, empty = " not in (", " and ", "1 = 1"
	}
	if len(values) == 0 {
		return q.WhereRaw(empty)
	}
	field := q.field(column)
	var parts []string
	for chunk := range slices.Chunk(values, 1000) {
		nums := make([]string, len(chunk))
		for i, n := range chunk {
			if n < 0 {
				nums[i] = strconv.FormatInt(int64(n), 10)
			} else {
				nums[i] = strconv.FormatUint(uint64(n), 10)
			}
		}
		parts = append(parts, field+op+strings.Join(nums, ", ")+")")
	}
	if len(parts) == 1 {
		return q.WhereRaw(parts[0])
	}
	return q.WhereRaw("(" + strings.Join(parts, sep) + ")")
}

func (q Query) WhereDate(column, op string, value any) Query {
	if t, ok := value.(time.Time); ok {
		value = t.Format(time.DateOnly)
	}
	sql := "trunc(" + q.field(column) + ") " + q.operator(op) + " to_date(?, 'YYYY-MM-DD')"
	return q.WhereRaw(sql, value)
}

var seconds = regexp.MustCompile("^[0-9]{2}:[0-9]{2}:[0-9]{2}")

func (q Query) WhereTime(column, op string, value string) Query {
	format := "HH24:MI"
	if seconds.MatchString(value) {
		format += ":SS"
	}
	sql := "TO_CHAR(" + q.field(column) + ", '" + format + "') " + q.operator(op) + " ?"
	return q.WhereRaw(sql, value)
}
func (q Query) WhereDatePart(part, column, op string, value int) Query {
	switch part {
	case "year", "month", "day", "hour", "minute", "second":
	default:
		q.fail(errors.New("oracle: invalid date part"))
		return q
	}
	sql := "extract (" + part + " from " + q.field(column) + ") " + q.operator(op) + " ?"
	return q.WhereRaw(sql, value)
}

var pathSegment = regexp.MustCompile("^([^\\[\\]]*)((?:\\[(?:[0-9]+|\\*)\\])*)$")

func (q *Query) jsonPath(selector string, plain bool) (string, string) {
	parts := strings.Split(selector, "->")
	field, path := q.cfg.column(parts[0]), "$"
	for _, seg := range parts[1:] {
		m := pathSegment.FindStringSubmatch(seg)
		if seg == "" || m == nil {
			q.fail(errors.New("oracle: invalid JSON path"))
			return "", ""
		}
		if m[1] != "" {
			if plain && simpleName.MatchString(m[1]) {
				path += "." + m[1]
			} else {
				quoted, _ := json.Marshal(m[1])
				path += "." + string(quoted)
			}
		}
		path += m[2]
	}
	return field, path
}

func (q Query) WhereJSONContainsKey(selector string) Query {
	q.require(12, "JSON query operations")
	field, path := q.jsonPath(selector, false)
	return q.WhereRaw("json_exists(" + field + ", " + literal(path) + ")")
}
func (q Query) WhereJSONLength(selector, op string, n int) Query {
	q.require(12, "JSON query operations")
	field, path := q.jsonPath(selector, false)
	sql := "(SELECT COUNT(*) FROM JSON_TABLE(" + field + ", " + literal(path+"[*]") + " COLUMNS (val PATH '$')) ) " + q.operator(op) + " ?"
	return q.WhereRaw(sql, n)
}
func (q Query) WhereJSONContains(selector string, value any) Query {
	return q.jsonContains(selector, value, false)
}
func (q Query) WhereJSONDoesntContain(selector string, value any) Query {
	return q.jsonContains(selector, value, true)
}
func (q Query) jsonContains(selector string, value any, not bool) Query {
	q.require(12, "JSON query operations")
	field, path := q.jsonPath(selector, true)
	args := []any{value}
	if v := reflect.ValueOf(value); v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
		var err error
		args, err = elements(value)
		q.fail(err)
	}
	if len(args) == 0 {
		if not {
			return q.WhereRaw("0 = 1")
		}
		return q.WhereRaw("1 = 1")
	}
	sql := "EXISTS (SELECT 1 FROM JSON_TABLE(" + field + ", " + literal(path+"[*]") + " COLUMNS (value VARCHAR2(4000) PATH '$')) jt WHERE jt.value"
	if not {
		sql = "NOT " + sql
	}
	if len(args) == 1 {
		sql += "=?)"
	} else {
		sql += " IN (" + placeholders(len(args)) + ") HAVING COUNT(DISTINCT jt.value) = " + strconv.Itoa(len(args)) + ")"
	}
	return q.WhereRaw(sql, args...)
}

func (q *Query) vector(column string, v []float64) (string, string) {
	q.require(23, "vector operations")
	if len(v) == 0 {
		q.fail(errors.New("oracle: empty query vector"))
	}
	buf, err := json.Marshal(v)
	q.fail(err)
	return "vector_distance(" + q.field(column) + ", to_vector(?), cosine)", string(buf)
}
func (q Query) SelectVectorDistance(column string, v []float64, as string) Query {
	sql, x := q.vector(column, v)
	return q.SelectRaw(sql+" as "+quote(as), x)
}
func (q Query) WhereVectorDistanceLessThan(column string, v []float64, threshold float64) Query {
	sql, x := q.vector(column, v)
	return q.WhereRaw(sql+" <= ?", x, threshold)
}
func (q Query) WhereVectorSimilarTo(column string, v []float64, similarity float64) Query {
	return q.WhereVectorDistanceLessThan(column, v, 1-similarity).OrderByVectorDistance(column, v)
}
func (q Query) OrderByVectorDistance(column string, v []float64) Query {
	sql, x := q.vector(column, v)
	return q.OrderByRaw(sql+" asc", x)
}
