package oracle

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// spatialSQL resolves ownership inside the block on the writer. A subsequent
// index migration must preserve custom bounds and tolerance from earlier DDL.
func (b *Blueprint) spatialSQL(column string, srid int, replace bool, indexDDL string) string {
	owner, table := b.cfg.physical(b.name)
	own := "sys_context('USERENV','CURRENT_SCHEMA') = user"
	if owner != "" {
		own = literal(owner) + " = user"
	}
	foreign := "null;"
	if indexDDL != "" {
		foreign = "raise_application_error(-20001,'Create spatial indexes as the table owner');"
	}
	sridSQL, probe := "null", ""
	if srid > 0 {
		sridSQL = strconv.Itoa(srid)
		probe = "select count(*) into geodetic from mdsys.cs_srs where srid = " + sridSQL + " and wktext like 'GEOGCS%';"
	}
	tableSQL, colSQL := literal(table), literal(strings.ToUpper(column))
	filter := " where table_name = " + tableSQL + " and column_name = " + colSQL
	before, missing := "", " where not exists (select 1 from mdsys.user_sdo_geom_metadata"+filter+")"
	if replace {
		before = "delete from mdsys.user_sdo_geom_metadata" + filter + ";"
		missing = ""
	}
	after := ""
	if indexDDL != "" {
		after = "execute immediate " + literal(indexDDL) + ";"
	}
	return "declare geodetic number := 0; begin if " + own + " then " + probe + " " + before +
		" insert into mdsys.user_sdo_geom_metadata (table_name,column_name,diminfo,srid) select " + tableSQL + ", " + colSQL +
		", case when geodetic > 0 then mdsys.sdo_dim_array(mdsys.sdo_dim_element('LONG',-180,180,0.05),mdsys.sdo_dim_element('LAT',-90,90,0.05))" +
		" else mdsys.sdo_dim_array(mdsys.sdo_dim_element('X',-1000000000,1000000000,0.005),mdsys.sdo_dim_element('Y',-1000000000,1000000000,0.005))" +
		" end, " + sridSQL + " from dual" + missing + "; " + after + " else " + foreign + " end if; end;"
}

func (s Schema) Drop(ctx context.Context, table string) error { return s.drop(ctx, table, false, nil) }
func (s Schema) DropIfExists(ctx context.Context, table string) error {
	return s.drop(ctx, table, true, nil)
}
func (s Schema) DropColumns(ctx context.Context, table string, columns ...string) error {
	if len(columns) == 0 {
		return errors.New("oracle: DropColumns requires at least one column")
	}
	return s.drop(ctx, table, false, columns)
}

// Keep owner-specific cleanup conditional on an actual successful drop.
// A missing table, view, invalid column or failed constraint check must
// leave the corresponding metadata intact.
func (s Schema) drop(ctx context.Context, table string, ifExists bool, columns []string) error {
	return withWriter(ctx, func(conn *sql.Conn) error {
		owner, name := s.cfg.physical(table)
		var login, current string
		if err := conn.QueryRowContext(ctx, "select user, sys_context('USERENV','CURRENT_SCHEMA') from dual").Scan(&login, &current); err != nil {
			return err
		}
		if owner == "" {
			owner = current
		}
		own := login == owner
		var sequence string
		var prefs []string
		if own && len(columns) == 0 {
			var err error
			sequence, err = s.autoSequence(ctx, conn, table, name)
			if err != nil {
				return err
			}
			prefs, err = tablePreferences(ctx, conn, name)
			if err != nil {
				return err
			}
		}
		ddl := "drop table " + qualified(owner, name)
		if len(columns) > 0 {
			ddl = "alter table " + qualified(owner, name) + " drop ( " + quoted(columns) + " )"
		}
		if _, err := conn.ExecContext(ctx, ddl); err != nil {
			if ifExists && (ErrorCode(err) == 942 || ErrorCode(err) == 972) {
				return nil
			}
			return err
		}
		if !own {
			return nil
		}
		return cleanupDrop(ctx, conn, name, columns, sequence, prefs)
	})
}

func cleanupDrop(ctx context.Context, conn *sql.Conn, name string, columns []string, sequence string, prefs []string) error {
	filter := "table_name=?"
	args := []any{name}
	if len(columns) > 0 {
		filter += " and column_name in (" + placeholders(len(columns)) + ")"
		for _, col := range columns {
			args = append(args, strings.ToUpper(col))
		}
	}
	// The Spatial component is optional. Qualifying MDSYS prevents a
	// same-named application table from shadowing the public synonym.
	_, err := conn.ExecContext(ctx, "delete from mdsys.user_sdo_geom_metadata where "+filter, args...)
	if err != nil && ErrorCode(err) != 942 {
		return err
	}
	if sequence != "" {
		if _, err := conn.ExecContext(ctx, "drop sequence "+sequence); err != nil && ErrorCode(err) != 2289 {
			return err
		}
	}
	for _, pref := range prefs {
		if _, err := conn.ExecContext(ctx, "begin ctxsys.ctx_ddl.drop_preference(?); end;", pref); err != nil {
			return err
		}
	}
	return nil
}

func tablePreferences(ctx context.Context, conn *sql.Conn, name string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "select idx_name from ctxsys.ctx_user_indexes where idx_table = ?", name)
	if ErrorCode(err) == 942 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var idx string
		if err := rows.Scan(&idx); err != nil {
			return nil, err
		}
		if base, ok := strings.CutSuffix(idx, "_0"); ok {
			names = append(names, strings.ToUpper(preferenceName(base)))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var prefs []string
	for _, n := range names {
		var found string
		err := conn.QueryRowContext(ctx, "select pre_name from ctxsys.ctx_user_preferences where pre_name=?", n).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) || ErrorCode(err) == 942 {
			continue
		}
		if err != nil {
			return nil, err
		}
		prefs = append(prefs, found)
	}
	return prefs, nil
}

func (s Schema) DropFullText(ctx context.Context, index string, count int) error {
	if count <= 0 {
		return errors.New("oracle: specify the number of text columns")
	}
	if count == 1 {
		return s.DropIndex(ctx, index)
	}
	for i := range count {
		if err := s.DropIndex(ctx, index+"_"+strconv.Itoa(i)); err != nil {
			return err
		}
	}
	_, err := execute(ctx, "begin ctxsys.ctx_ddl.drop_preference(?); end;", []any{preferenceName(index)})
	return err
}
