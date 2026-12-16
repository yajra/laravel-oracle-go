package oracle

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// DropAllTables permanently drops the login's tables with CASCADE CONSTRAINTS
// and PURGE, then drops its non-identity sequences. Use a dedicated schema.
// Views and types are separate operations. Oracle DDL cannot be rolled back.
func (s Schema) DropAllTables(ctx context.Context) error {
	return s.reset(ctx, func(conn *sql.Conn, owner string) error {
		tables, err := objectNames(ctx, conn, `select table_name from user_tables
			where secondary='N' and nested='NO' and (iot_type is null or iot_type='IOT') order by table_name`)
		if err != nil {
			return err
		}
		for _, name := range tables {
			prefs, err := tablePreferences(ctx, conn, name)
			if err != nil {
				return err
			}
			if _, err = conn.ExecContext(ctx, "drop table "+dictionaryObject(owner, name)+" cascade constraints purge"); err != nil {
				return err
			}
			if err := cleanupDrop(ctx, conn, name, nil, "", prefs); err != nil {
				return err
			}
		}
		return dropObjects(ctx, conn, owner, `select sequence_name from user_sequences where substr(sequence_name,1,7)<>'ISEQ$$_'`, "sequence", "")
	})
}

// DropAllViews permanently drops every view owned by the login.
func (s Schema) DropAllViews(ctx context.Context) error {
	return s.reset(ctx, func(conn *sql.Conn, owner string) error {
		return dropObjects(ctx, conn, owner, "select view_name from user_views", "view", " cascade constraints")
	})
}

// DropAllTypes permanently drops the login's standalone user-defined types.
func (s Schema) DropAllTypes(ctx context.Context) error {
	return s.reset(ctx, func(conn *sql.Conn, owner string) error {
		return dropObjects(ctx, conn, owner, "select type_name from user_types where predefined='NO'", "type", " force")
	})
}

func (s Schema) reset(ctx context.Context, fn func(*sql.Conn, string) error) error {
	if s.cfg.Prefix != "" {
		return errors.New("oracle: a schema-wide drop requires an unprefixed connection")
	}
	return withWriter(ctx, func(conn *sql.Conn) error {
		var login, current string
		if err := conn.QueryRowContext(ctx, "select user, sys_context('USERENV','CURRENT_SCHEMA') from dual").Scan(&login, &current); err != nil {
			return err
		}
		if !s.ownsSchema(login, current) {
			return errors.New("oracle: schema-wide drops require the login's own application schema")
		}
		return fn(conn, login)
	})
}

func (s Schema) ownsSchema(login, current string) bool {
	return login == current && login != "SYS" && login != "SYSTEM" &&
		(s.cfg.Username == "" || strings.EqualFold(s.cfg.Username, login)) &&
		(s.cfg.SchemaPrefix == "" || strings.EqualFold(s.cfg.SchemaPrefix, login))
}

// Dictionary names may have been created as quoted mixed-case identifiers.
// Uppercasing them here could drop a different object with a similar name.
func dictionaryName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func dictionaryObject(owner, name string) string {
	return dictionaryName(owner) + "." + dictionaryName(name)
}

func objectNames(ctx context.Context, conn *sql.Conn, query string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func dropObjects(ctx context.Context, conn *sql.Conn, owner, query, kind, options string) error {
	names, err := objectNames(ctx, conn, query)
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := conn.ExecContext(ctx, "drop "+kind+" "+dictionaryObject(owner, name)+options); err != nil {
			return err
		}
	}
	return nil
}
