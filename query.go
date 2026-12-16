package oracle

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Quote quotes a qualified Oracle identifier, uppercasing each component as
// Laravel OCI8 does. A wildcard remains unquoted.
func Quote(name string) string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		parts[i] = quote(p)
	}
	return strings.Join(parts, ".")
}

func quote(name string) string {
	if name == "*" {
		return "*"
	}
	return quoteExact(strings.ToUpper(name))
}

// Preserve names already resolved by the Oracle dictionary or a SQL alias.
func quoteExact(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var aliasPattern = regexp.MustCompile("(?i)\\s+as\\s+")

func alias(name string) (string, string) {
	parts := aliasPattern.Split(strings.TrimSpace(name), 2)
	if len(parts) > 1 {
		return parts[0], parts[1]
	}
	return parts[0], ""
}
func tableAlias(name string) (string, string) {
	table, as := alias(name)
	if as == "" {
		if fields := strings.Fields(name); len(fields) == 2 {
			return fields[0], fields[1]
		}
	}
	return table, as
}

// A link is one identifier, even when it contains a domain. Split it before
// looking for an owner or a column, preserving the original model spelling.
var linkName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_$#]*(\.[a-zA-Z0-9_$#]+)*$`)

func splitLink(name string) (base, suffix string) {
	if stem, link, ok := strings.Cut(name, "@"); ok && stem != "" && linkName.MatchString(link) {
		return stem, name[len(stem):]
	}
	return name, ""
}

func quoteLink(suffix string) string {
	if suffix == "" {
		return ""
	}
	return "@" + quote(suffix[1:])
}

func (c Config) qualifiedTable(table, owner string) string {
	if i := strings.LastIndexByte(table, '.'); i >= 0 {
		owner, table = table[:i], table[i+1:]
	}
	result := quote(c.Prefix + table)
	if owner != "" {
		result = Quote(owner) + "." + result
	}
	return result
}

func (c Config) tableName(name string) string {
	table, as := tableAlias(name)
	table, link := splitLink(table)
	result := c.qualifiedTable(table, c.SchemaPrefix) + quoteLink(link)
	if as != "" {
		result += " " + quote(c.Prefix+as)
	}
	return result
}

func (c Config) column(name string) string {
	base, link := splitLink(name)
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return c.qualifiedTable(base[:i], "") + "." + quote(base[i+1:]) + quoteLink(link)
	}
	return quote(name)
}

func columnLabel(name string) string {
	base, _ := splitLink(name)
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return base[i+1:]
	}
	return name
}

type fragment struct {
	sql  string
	args []any
}

func expr(sql string, args ...any) fragment { return fragment{sql, slices.Clone(args)} }
func combine(items []fragment, sep string) fragment {
	var b strings.Builder
	var args []any
	for i, item := range items {
		if i != 0 {
			b.WriteString(sep)
		}
		b.WriteString(item.sql)
		args = append(args, item.args...)
	}
	return fragment{b.String(), args}
}

// add gives copies of the builder independent backing arrays on append.
func add[T any](items []T, item T) []T { return append(slices.Clip(items), item) }

type projection struct {
	fragment
	label string
}
type join struct {
	fragment
	name         string
	dependencies []string
}

// Query is an immutable Oracle query. Builder calls are safe to branch.
// The execution context, including its active transaction, is supplied last.
type Query struct {
	cfg                                     Config
	table                                   string
	source                                  fragment
	columns                                 []projection
	joins                                   []join
	wheres, groups, havings, orders, unions []fragment
	limit, offset                           *int
	distinct                                bool
	lock                                    string
	partition                               string
	fullTextLabel                           int
	err                                     error
}

// String omits bound values, including credentials used in write queries.
func (q Query) String() string   { return "Oracle query on " + q.table }
func (q Query) GoString() string { return q.String() }

func (c Config) Table(name string) Query {
	q := Query{cfg: c.grammar(), table: name, source: expr(c.tableName(name)), err: c.validateGrammar()}
	if strings.TrimSpace(name) == "" {
		q.fail(errors.New("oracle: missing table name"))
	}
	return q
}

func (q *Query) fail(err error) {
	if q.err == nil {
		q.err = err
	}
}
func (q *Query) require(min int, feature string) {
	if level(q.cfg.ServerVersion) < min*100 {
		q.fail(fmt.Errorf("oracle: %s require Oracle %d or newer", feature, min))
	}
}
func (q *Query) field(name string) string {
	if strings.Contains(name, "->") {
		q.require(12, "JSON query operations")
		field, path := q.jsonPath(name, false)
		return "json_value(" + field + ", " + literal(path) + ")"
	}
	return q.cfg.column(name)
}

func (q Query) Select(fields ...string) Query {
	q.columns = nil
	return q.AddSelect(fields...)
}
func (q Query) AddSelect(fields ...string) Query {
	for _, field := range fields {
		name, as := alias(field)
		sql := q.field(name)
		label := columnLabel(name)
		if as != "" {
			sql += " as " + quote(as)
			label = as
		} else if strings.Contains(name, "->") {
			label = ""
		}
		q.columns = add(q.columns, projection{expr(sql), label})
	}
	return q
}

var rawLabel = regexp.MustCompile(`(?i)\s+as\s+([a-z][a-z0-9_$#]*)\s*$`)

// SelectRaw appends a trusted SQL expression with separately bound values.
func (q Query) SelectRaw(sql string, args ...any) Query {
	// Only project a known, unquoted trailing alias through a legacy page.
	// CAST contains its own AS, and a raw selection may have several fields.
	// For other expressions keep t2.* and hide the helper by position.
	var label string
	if !strings.Contains(sql, ",") {
		if m := rawLabel.FindStringSubmatch(sql); m != nil {
			label = m[1]
		}
	}
	q.columns = add(q.columns, projection{expr(sql, args...), label})
	return q
}
func (q Query) SelectSub(sub Query, as string) Query {
	sql, args, err := sub.ToSQL()
	q.fail(err)
	q.columns = add(q.columns, projection{expr("("+sql+") as "+quote(as), args...), as})
	return q
}
func (q Query) Distinct() Query { q.distinct = true; return q }
func (q Query) GroupBy(fields ...string) Query {
	for _, name := range fields {
		q.groups = add(q.groups, expr(q.field(name)))
	}
	return q
}
func (q Query) Having(field, op string, value any) Query {
	q.havings = add(q.havings, expr(q.field(field)+" "+q.operator(op)+" ?", value))
	return q
}
func (q Query) OrderBy(column string) Query {
	field := q.field(column)
	return q.OrderByRaw(field + " asc")
}
func (q Query) OrderByDesc(column string) Query {
	field := q.field(column)
	return q.OrderByRaw(field + " desc")
}
func (q Query) OrderByRaw(sql string, args ...any) Query {
	q.orders = add(q.orders, expr(sql, args...))
	return q
}
func (q Query) InRandomOrder() Query { return q.OrderByRaw("DBMS_RANDOM.RANDOM") }
func (q Query) Limit(n int) Query {
	if n < 0 {
		q.fail(errors.New("oracle: negative limit"))
	}
	q.limit = &n
	return q
}
func (q Query) Offset(n int) Query {
	if n < 0 {
		q.fail(errors.New("oracle: negative offset"))
	}
	q.offset = &n
	return q
}
func (q Query) ForPage(page, size int) Query {
	if size <= 0 || page <= 0 || page-1 > int(^uint(0)>>1)/size {
		q.fail(errors.New("oracle: invalid page"))
		return q
	}
	return q.Offset((page - 1) * size).Limit(size)
}
func (q Query) GroupLimit(n int, partition string) Query {
	if strings.TrimSpace(partition) == "" {
		q.fail(errors.New("oracle: group limit needs a partition column"))
	}
	q.partition = partition
	return q.Limit(n)
}
func (q Query) LockForUpdate() Query        { q.lock = "for update"; return q }
func (q Query) SharedLock() Query           { return q.LockForUpdate() }
func (q Query) LockRaw(clause string) Query { q.lock = clause; return q }
func (q Query) Union(other Query) Query     { return q.union(other, "union") }
func (q Query) UnionAll(other Query) Query  { return q.union(other, "union all") }
func (q Query) union(other Query, op string) Query {
	sql, args, err := other.ToSQL()
	q.fail(err)
	q.unions = add(q.unions, expr(op+" ("+sql+")", args...))
	return q
}

// FromSub uses a derived table without Oracle's unsupported AS table syntax.
func (c Config) FromSub(sub Query, as string) Query {
	sql, args, err := sub.ToSQL()
	q := c.Table(as)
	q.fail(err)
	q.source = expr("("+sql+") "+quote(c.Prefix+as), args...)
	return q
}

func (q Query) Join(table, left, op, right string) Query {
	return q.join("inner", table, left, op, right)
}
func (q Query) LeftJoin(table, left, op, right string) Query {
	return q.join("left", table, left, op, right)
}
func (q Query) RightJoin(table, left, op, right string) Query {
	return q.join("right", table, left, op, right)
}
func (q Query) CrossJoin(table string) Query { return q.join("cross", table, "", "", "") }

func qualifier(table string) string {
	base, as := tableAlias(table)
	base, _ = splitLink(base)
	return cmp.Or(as, base[strings.LastIndexByte(base, '.')+1:])
}
func (q Query) join(kind, table, left, op, right string) Query {
	return q.joinSource(kind, expr(q.cfg.tableName(table)), qualifier(table), left, op, right)
}

func (q Query) joinSource(kind string, source fragment, as, left, op, right string) Query {
	j := join{name: strings.ToUpper(as), fragment: source}
	j.sql = kind + " join " + source.sql
	if kind != "cross" {
		j.sql += " on " + q.field(left) + " " + q.operator(op) + " " + q.field(right)
		for _, name := range []string{left, right} {
			if prefix, _, ok := strings.Cut(name, "."); ok && !strings.EqualFold(prefix, j.name) {
				j.dependencies = append(j.dependencies, strings.ToUpper(prefix))
			}
		}
	}
	q.joins = add(q.joins, j)
	return q
}

func (q Query) JoinSub(sub Query, as, left, op, right string) Query {
	return q.joinSub("inner", sub, as, left, op, right)
}
func (q Query) LeftJoinSub(sub Query, as, left, op, right string) Query {
	return q.joinSub("left", sub, as, left, op, right)
}
func (q Query) RightJoinSub(sub Query, as, left, op, right string) Query {
	return q.joinSub("right", sub, as, left, op, right)
}
func (q Query) CrossJoinSub(sub Query, as string) Query {
	return q.joinSub("cross", sub, as, "", "", "")
}
func (q Query) joinSub(kind string, sub Query, as, left, op, right string) Query {
	sql, args, err := sub.ToSQL()
	q.fail(err)
	return q.joinSource(kind, expr("("+sql+") "+quote(q.cfg.Prefix+as), args...), as, left, op, right)
}
func (q Query) JoinLateral(sub Query, as string, left bool) Query {
	q.require(12, "lateral joins")
	sql, args, err := sub.ToSQL()
	q.fail(err)
	kind := "inner"
	if left {
		kind = "left"
	}
	q.joins = add(q.joins, join{fragment: expr(kind+" join lateral ("+sql+") "+quote(q.cfg.Prefix+as)+" on 1 = 1", args...), name: strings.ToUpper(as)})
	return q
}

// Sort only dependencies between declared aliases. Preserve the caller's
// order for cycles and the SQL order of each join's bindings.
func (q Query) orderedJoins() []fragment {
	pending := slices.Clone(q.joins)
	aliases := map[string]bool{}
	for _, j := range pending {
		aliases[j.name] = true
	}
	var result []fragment
	for len(pending) > 0 {
		i := slices.IndexFunc(pending, func(j join) bool {
			return !slices.ContainsFunc(j.dependencies, func(k string) bool { return aliases[k] })
		})
		if i < 0 {
			result = nil
			for _, j := range q.joins {
				result = append(result, j.fragment)
			}
			return result
		}
		result = append(result, pending[i].fragment)
		delete(aliases, pending[i].name)
		pending = slices.Delete(pending, i, i+1)
	}
	return result
}

func (q Query) fromWhere() fragment {
	parts := []fragment{q.source}
	parts = append(parts, q.orderedJoins()...)
	if len(q.wheres) > 0 {
		parts = append(parts, expr("where"), combine(q.wheres, " "))
	}
	return combine(parts, " ")
}

func (q Query) outerColumns() string {
	if len(q.columns) == 0 {
		return "t2.*"
	}
	cols := make([]string, len(q.columns))
	for i, p := range q.columns {
		if p.label == "" || p.label == "*" || strings.EqualFold(p.label, "rn") {
			return "t2.*"
		}
		cols[i] = "t2." + quote(p.label)
	}
	return strings.Join(cols, ", ")
}

// Pagination can add an extra column to a wildcard projection. Keep its
// position with the compiled statement so a real RN alias is never removed.
type helperColumn uint8

const (
	noHelper helperColumn = iota
	firstRowNumber
	lastGroupNumber
)

type selectPlan struct {
	fragment
	helper helperColumn
}

// rowLabel keeps a projected alias distinct from the pagination counter.
// A quoted lowercase fallback avoids ordinary uppercase Oracle columns.
func (q Query) rowLabel(name string) string {
	candidate := quoteExact(name)
	if name == "LARAVEL_ROW" && (len(q.columns) == 0 || slices.ContainsFunc(q.columns, func(p projection) bool { return p.label == "*" || p.label == "" })) {
		candidate = `"laravel_group_row"`
	}
	for i := 1; slices.ContainsFunc(q.columns, func(p projection) bool {
		return strings.Contains(p.sql, candidate) || (p.label != "" && quote(p.label) == candidate)
	}); i++ {
		candidate = fmt.Sprintf(`"laravel_counter_%d"`, i)
	}
	return candidate
}

func (q Query) pageSQL(sql string, union bool) (string, helperColumn) {
	if q.limit == nil && q.offset == nil {
		return sql, noHelper
	}
	offset := 0
	if q.offset != nil {
		offset = *q.offset
	}
	if level(q.cfg.ServerVersion) >= 1200 && q.lock == "" {
		if q.limit != nil && !union {
			sql = strings.Replace(sql, "select ", "select /*+ FIRST_ROWS("+strconv.Itoa(*q.limit)+") */ ", 1)
		}
		sql += fmt.Sprintf(" offset %d rows", offset)
		if q.limit != nil {
			sql += fmt.Sprintf(" fetch next %d rows only", *q.limit)
		}
		return sql, noHelper
	}
	if q.limit != nil && *q.limit == 1 && (q.offset == nil || (union && offset == 0)) {
		return "select * from (" + sql + ") where rownum = 1", noHelper
	}
	constraint := fmt.Sprintf(">= %d", uint(offset)+1)
	if q.limit != nil {
		constraint = fmt.Sprintf("between %d and %d", uint(offset)+1, uint(offset)+uint(*q.limit))
	}
	columns := q.outerColumns()
	helper := noHelper
	if columns == "t2.*" {
		helper = firstRowNumber
	}
	row := q.rowLabel("rn")
	return "select " + columns + " from ( select rownum AS " + row + ", t1.* from (" + sql + ") t1 ) t2 where t2." + row + " " + constraint, helper
}

// ToSQL returns the PHP-style SQL and ordered binds before driver rebinding.
func (q Query) ToSQL() (string, []any, error) {
	stmt, err := q.compileSelect()
	return stmt.sql, stmt.args, err
}

func (q Query) compileSelect() (selectPlan, error) {
	if q.err != nil {
		return selectPlan{}, q.err
	}
	if q.source.sql == "" {
		return selectPlan{}, errors.New("oracle: missing table")
	}
	// FOR UPDATE cannot lock a ROWNUM-wrapped inline view (ORA-02014).
	// Page the row IDs and lock the corresponding base rows in one statement.
	if q.lock != "" && (q.offset != nil || (q.limit != nil && (*q.limit != 1 || len(q.orders) > 0))) {
		if q.distinct || len(q.groups)+len(q.havings)+len(q.unions)+len(q.joins) > 0 || q.partition != "" || q.source.sql != q.cfg.tableName(q.table) {
			return selectPlan{}, errors.New("oracle: paginated locks require a single base table")
		}
		key := qualifier(q.table) + ".rowid"
		page := q.Select(key + " as laravel_rowid")
		page.lock = ""
		q.wheres, q.offset, q.limit = nil, nil, nil
		return q.WhereIn(key, page).compileSelect()
	}
	var cols []fragment
	for _, p := range q.columns {
		cols = append(cols, p.fragment)
	}
	if len(cols) == 0 {
		cols = []fragment{expr("*")}
	}
	order := combine(q.orders, ", ")
	var groupRow string
	if q.partition != "" {
		if len(q.unions) > 0 || q.lock != "" {
			return selectPlan{}, errors.New("oracle: group limit cannot be combined with unions or row locks")
		}
		if len(cols) == 1 && cols[0].sql == "*" {
			cols[0] = expr(quote(q.cfg.Prefix+qualifier(q.table)) + ".*")
		}
		groupRow = q.rowLabel("LARAVEL_ROW")
		cols = append(cols, expr("row_number() over (partition by "+q.field(q.partition)+" order by "+cmp.Or(order.sql, "null")+") as "+groupRow, order.args...))
		order = fragment{}
	}
	keyword := "select"
	if q.distinct {
		keyword += " distinct"
	}
	parts := []fragment{expr(keyword), combine(cols, ", "), expr("from"), q.fromWhere()}
	if len(q.groups) > 0 {
		parts = append(parts, expr("group by"), combine(q.groups, ", "))
	}
	if len(q.havings) > 0 {
		parts = append(parts, expr("having"), combine(q.havings, " and "))
	}
	if q.err != nil {
		return selectPlan{}, q.err
	}
	union := len(q.unions) > 0
	if union {
		base := combine(parts, " ")
		base.sql = "(" + base.sql + ")"
		parts = append([]fragment{base}, q.unions...)
	}
	if order.sql != "" {
		parts = append(parts, expr("order by"), order)
	}
	stmt := selectPlan{fragment: combine(parts, " ")}
	if q.partition != "" {
		offset := 0
		if q.offset != nil {
			offset = *q.offset
		}
		stmt.helper = lastGroupNumber
		stmt.sql = fmt.Sprintf(`select * from (%s) "LARAVEL_TABLE" where %s <= %d`, stmt.sql, groupRow, uint(*q.limit)+uint(offset))
		if q.offset != nil {
			stmt.sql += fmt.Sprintf(" and %s > %d", groupRow, offset)
		}
		stmt.sql += " order by " + groupRow
	} else {
		stmt.sql, stmt.helper = q.pageSQL(stmt.sql, union)
	}
	if q.lock != "" {
		stmt.sql += " " + q.lock
	}
	return stmt, nil
}
