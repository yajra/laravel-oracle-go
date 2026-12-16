package oracle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.laravel.com/db"
)

// DumpSchema uses Oracle Client's exp utility to export the connected
// owner's definitions without row data. The file must not already exist.
func (c Config) DumpSchema(ctx context.Context, path string) error {
	return c.export(ctx, path, "OWNER="+strings.ToUpper(c.Username))
}

// DumpTables exports selected tables without row data. Names are logical
// names in the login's own schema. The table prefix is applied once.
func (c Config) DumpTables(ctx context.Context, path string, tables ...string) error {
	if len(tables) == 0 {
		return errors.New("oracle: specify at least one table to export")
	}
	names := make([]string, len(tables))
	for i, name := range tables {
		if name == "" || !simpleName.MatchString(c.Prefix+name) {
			return errors.New("oracle: invalid export table name")
		}
		names[i] = strings.ToUpper(c.Prefix + name)
	}
	return c.export(ctx, path, "TABLES="+strings.Join(names, ","))
}

func (c Config) export(ctx context.Context, path, scope string) error {
	cmd, err := c.utility(ctx, "exp", path, scope, "ROWS=N")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err == nil {
		err = runUtility(ctx, cmd)
	}
	if err == nil {
		var info os.FileInfo
		if info, err = os.Stat(path); err == nil && info.Size() == 0 {
			err = errors.New("oracle: exp produced an empty file")
		}
	}
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// LoadSchema imports a trusted exp dump into the same owner using imp.
// The utility opens its own connection and DDL cannot be rolled back.
func (c Config) LoadSchema(ctx context.Context, path string) error {
	owner := strings.ToUpper(c.Username)
	cmd, err := c.utility(ctx, "imp", path, "FROMUSER="+owner, "TOUSER="+owner, "ROWS=N")
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("oracle: expected a nonempty schema dump file")
	}
	return runUtility(ctx, cmd)
}

func (c Config) utility(ctx context.Context, tool, path string, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db.InTransaction(ctx) {
		return nil, errors.New("oracle: schema tools require a separate connection outside a transaction")
	}
	host, _, _ := strings.Cut(c.Host, ",")
	host = strings.TrimSpace(host)
	if !simpleName.MatchString(c.Username) || c.ExternalAuth || c.Password == "" || strings.ContainsAny(c.Password, "\x00\r\n") ||
		!netPart.MatchString(host) || !netPart.MatchString(c.ServiceName) || c.Port < 1 || c.Port > 65535 || (c.Protocol != "" && !strings.EqualFold(c.Protocol, "tcp")) || c.TNS != "" {
		return nil, errors.New("oracle: exp and imp require a TCP host, port, service name and password authentication")
	}
	for _, owner := range []string{c.CurrentSchema, c.SchemaPrefix} {
		if owner != "" && !strings.EqualFold(c.Username, owner) {
			return nil, errors.New("oracle: exp and imp operate on the login's own schema")
		}
	}
	if filepath.Ext(path) == "" || strings.ContainsAny(path, "\x00\r\n\",") {
		return nil, errors.New("oracle: use a dump filename with an extension and no quotes or commas")
	}

	// Keep the password out of process arguments and the child environment.
	// Pass arguments directly to exp/imp, including the quotes their own
	// FILE parser needs to support paths containing spaces.
	target := c.Username + "@" + net.JoinHostPort(host, strconv.Itoa(c.Port)) + "/" + c.ServiceName
	exe := tool
	if filepath.IsAbs(c.LibDir) {
		bin := filepath.Join(c.LibDir, tool)
		if info, err := os.Stat(bin); err == nil && info.Mode().IsRegular() {
			exe = bin
		}
	}
	cmd := exec.CommandContext(ctx, exe, append([]string{target, "FILE=\"" + path + "\""}, args...)...)
	cmd.Stdin = strings.NewReader(c.Password + "\n")
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "ORACLE_HOME", "TNS_ADMIN", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH", "SystemRoot"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "NLS_LANG=AMERICAN_AMERICA.AL32UTF8")
	return cmd, nil
}

// Original exp may report EXP-00011 (missing table) even with exit code 0.
// Only include diagnostic codes in errors. Utility output may echo credentials.
var utilityCode = regexp.MustCompile("(?m)^(?:ORA|EXP|IMP)-[0-9]{5}")

func runUtility(ctx context.Context, cmd *exec.Cmd) error {
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if codes := utilityCode.FindAllString(string(out), -1); len(codes) > 0 {
		return fmt.Errorf("oracle: %s reported %s", filepath.Base(cmd.Path), strings.Join(codes, ", "))
	}
	if err != nil {
		return fmt.Errorf("oracle: %s: %w", filepath.Base(cmd.Path), err)
	}
	return nil
}
