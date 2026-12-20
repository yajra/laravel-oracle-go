// Package oracle adds Oracle SQL, schema operations and stored routines to
// Laravel for Go. Applications choose their Oracle connector in Options.Drivers.
package oracle

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/config"
)

// Config holds Oracle Net settings, session defaults and SQL compatibility.
// Start with DefaultConfig to retain defaults when changing individual fields.
type Config struct {
	TNS                                                                         string `json:"-"`
	Host, Database, ServiceName                                                 string
	Port                                                                        int
	Password                                                                    string `json:"-"`
	Protocol, Username, Charset                                                 string
	Prefix, SchemaPrefix, CurrentSchema, Edition                                string
	ServerVersion, LoadBalance                                                  string
	ConnectTimeout, RetryCount, RetryDelay, TransportConnectTimeout, ExpireTime int
	MaxNameLen                                                                  int
	SessionVars, Session                                                        map[string]string
	SkipSessionVars, ExternalAuth, BlobAsStream                                 bool
	LibDir                                                                      string
}

func DefaultConfig() Config {
	return Config{
		Port: 1521, Protocol: "TCP", Charset: "AL32UTF8", Edition: "ora$base",
		ServerVersion: "11g", LoadBalance: "yes", RetryCount: 3, RetryDelay: 1,
		TransportConnectTimeout: 60, MaxNameLen: 30,
	}
}

// String avoids writing credentials or arbitrary TNS descriptors to logs.
func (c Config) String() string   { return "Oracle (" + c.ServerVersion + ")" }
func (c Config) GoString() string { return c.String() }

// Builders only need SQL settings. Do not retain connection credentials,
// arbitrary session variables or a TNS descriptor in every query.
func (c Config) grammar() Config {
	return Config{Prefix: c.Prefix, SchemaPrefix: c.SchemaPrefix, MaxNameLen: c.MaxNameLen, ServerVersion: c.ServerVersion}
}

func (c Config) clone() Config {
	c.SessionVars = maps.Clone(c.SessionVars)
	c.Session = maps.Clone(c.Session)
	return c
}

func FromEnv(e *config.Env) Config {
	c := DefaultConfig()
	c.TNS = e.String("DB_TNS", "")
	c.Host = e.String("DB_HOST", "")
	c.Port = e.Int("DB_PORT", c.Port)
	c.Database = e.String("DB_DATABASE", "")
	c.ServiceName = e.String("DB_SERVICE_NAME", "")
	c.Username = e.String("DB_USERNAME", "")
	c.Password = e.String("DB_PASSWORD", "")
	c.Charset = e.String("DB_CHARSET", c.Charset)
	c.Protocol = e.String("DB_PROTOCOL", c.Protocol)
	c.Prefix = e.String("DB_PREFIX", "")
	c.SchemaPrefix = e.String("DB_SCHEMA_PREFIX", "")
	c.CurrentSchema = e.String("DB_SCHEMA", "")
	c.Edition = e.String("DB_EDITION", c.Edition)
	c.ServerVersion = e.String("DB_SERVER_VERSION", c.ServerVersion)
	c.LoadBalance = e.String("DB_LOAD_BALANCE", c.LoadBalance)
	c.ConnectTimeout = e.Int("DB_CONNECT_TIMEOUT", 0)
	c.RetryCount = e.Int("DB_RETRY_COUNT", c.RetryCount)
	c.RetryDelay = e.Int("DB_RETRY_DELAY", c.RetryDelay)
	c.TransportConnectTimeout = e.Int("DB_TRANSPORT_CONNECT_TIMEOUT", c.TransportConnectTimeout)
	c.ExpireTime = e.Int("DB_EXPIRE_TIME", 0)
	c.MaxNameLen = e.Int("ORA_MAX_NAME_LEN", c.MaxNameLen)
	c.BlobAsStream = e.Bool("DB_BLOB_AS_STREAM", false)
	c.LibDir = e.String("OCI_LIB_DIR", "")
	return c
}

var (
	versionPattern = regexp.MustCompile("(?i)^([1-9][0-9])(?:(?:c|g|ai)(?:r([12]))?|(?:[.]([0-9]+)(?:[.][0-9]+)*)?)$")
	netPart        = regexp.MustCompile("^[A-Za-z0-9_.:#$-]+$")
	simpleName     = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_$#]*$")
)

func level(version string) int {
	m := versionPattern.FindStringSubmatch(cmp.Or(version, "11g"))
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	release, _ := strconv.Atoi(cmp.Or(m[2], m[3], "0"))
	return n*100 + min(release, 99)
}

func (c Config) validateGrammar() error {
	if level(c.ServerVersion) < 1100 {
		return errors.New("oracle: invalid DB_SERVER_VERSION, expected 11g or newer")
	}
	if c.MaxNameLen != 0 && (c.MaxNameLen < 1 || c.MaxNameLen > 128 || len(c.Prefix) >= c.MaxNameLen) {
		return errors.New("oracle: ORA_MAX_NAME_LEN must fit the prefix and be between 1 and 128")
	}
	return nil
}

// DSN builds the same descriptor as OracleConnector. Explicit TNS strings
// (including aliases and Easy Connect strings) bypass descriptor construction.
func (c Config) DSN() (string, error) {
	if err := c.validateGrammar(); err != nil {
		return "", err
	}
	if c.TNS != "" {
		return c.TNS, nil
	}
	if c.Port < 1 || c.Port > 65535 {
		return "", errors.New("oracle: DB_PORT must be between 1 and 65535")
	}
	protocol := strings.ToUpper(cmp.Or(c.Protocol, "TCP"))
	if protocol != "TCP" && protocol != "TCPS" {
		return "", errors.New("oracle: expected TCP or TCPS")
	}
	service := "SID = " + c.Database
	if c.ServiceName != "" {
		service = "SERVICE_NAME = " + c.ServiceName
	}
	if !netPart.MatchString(cmp.Or(c.ServiceName, c.Database)) {
		return "", errors.New("oracle: set DB_SERVICE_NAME or DB_DATABASE, or supply DB_TNS")
	}
	var b strings.Builder
	b.WriteString("(DESCRIPTION = ")
	hosts := strings.Split(c.Host, ",")
	for _, host := range hosts {
		host = strings.TrimSpace(host)
		if !netPart.MatchString(host) {
			return "", errors.New("oracle: missing or invalid DB_HOST")
		}
		fmt.Fprintf(&b, "(ADDRESS = (PROTOCOL = %s)(HOST = %s)(PORT = %d))", protocol, host, c.Port)
	}
	if len(hosts) > 1 {
		balance := cmp.Or(c.LoadBalance, "yes")
		if !slices.Contains([]string{"yes", "no", "on", "off", "true", "false"}, strings.ToLower(balance)) {
			return "", errors.New("oracle: invalid DB_LOAD_BALANCE")
		}
		fmt.Fprintf(&b, " (LOAD_BALANCE = %s) (FAILOVER = on)", balance)
	}
	version := level(c.ServerVersion)
	for _, v := range []struct {
		name           string
		value, minimum int
	}{
		{"CONNECT_TIMEOUT", c.ConnectTimeout, 1100}, {"RETRY_COUNT", c.RetryCount, 1200},
		{"RETRY_DELAY", c.RetryDelay, 1200}, {"TRANSPORT_CONNECT_TIMEOUT", c.TransportConnectTimeout, 1200}, {"EXPIRE_TIME", c.ExpireTime, 1900},
	} {
		if v.value < 0 {
			return "", fmt.Errorf("oracle: %s cannot be negative", v.name)
		}
		if v.value > 0 && version >= v.minimum {
			fmt.Fprintf(&b, " (%s = %d)", v.name, v.value)
		}
	}
	if len(hosts) > 1 {
		fmt.Fprintf(&b, " (CONNECT_DATA = (SERVER = DEDICATED) (%s)))", service)
	} else {
		fmt.Fprintf(&b, " (CONNECT_DATA =(%s)))", service)
	}
	return b.String(), nil
}

const dateFormat = "YYYY-MM-DD HH24:MI:SS"

func literal(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// SessionSQL returns one ALTER SESSION statement. Session overrides CurrentSchema
// and SessionVars. A configured edition always wins.
func (c Config) SessionSQL() (string, error) {
	if c.SkipSessionVars {
		return "", nil
	}
	keys := []string{"NLS_TIME_FORMAT", "NLS_DATE_FORMAT", "NLS_TIMESTAMP_FORMAT", "NLS_TIMESTAMP_TZ_FORMAT", "NLS_NUMERIC_CHARACTERS"}
	vars := map[string]string{
		"NLS_TIME_FORMAT": "HH24:MI:SS", "NLS_DATE_FORMAT": dateFormat, "NLS_TIMESTAMP_FORMAT": dateFormat,
		"NLS_TIMESTAMP_TZ_FORMAT": dateFormat + " TZH:TZM", "NLS_NUMERIC_CHARACTERS": ".,",
	}
	set := func(k, v string) {
		k = strings.ToUpper(k)
		if _, ok := vars[k]; !ok {
			keys = append(keys, k)
		}
		vars[k] = v
	}
	apply := func(m map[string]string) {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			set(k, m[k])
		}
	}
	apply(c.SessionVars)
	if c.CurrentSchema != "" {
		set("CURRENT_SCHEMA", c.CurrentSchema)
	}
	apply(c.Session)
	if c.Edition != "" {
		set("EDITION", c.Edition)
	}
	var parts []string
	for _, k := range keys {
		v := vars[k]
		if !simpleName.MatchString(k) {
			return "", errors.New("oracle: invalid session variable name")
		}
		if k == "CURRENT_SCHEMA" || k == "EDITION" {
			if !simpleName.MatchString(v) {
				return "", fmt.Errorf("oracle: invalid %s identifier", k)
			}
		} else {
			v = literal(v)
		}
		parts = append(parts, k+"  = "+v)
	}
	return "ALTER SESSION SET " + strings.Join(parts, " "), nil
}

// URL encodes a connection for db.Open. Treat the returned URL as a secret.
func (c Config) URL() (string, error) {
	if _, err := c.DSN(); err != nil {
		return "", err
	}
	if _, err := c.SessionSQL(); err != nil {
		return "", err
	}
	u := url.URL{Scheme: "oracle", User: url.UserPassword(c.Username, c.Password)}
	q := url.Values{}
	if c.TNS != "" {
		q.Set("tns", c.TNS)
	} else {
		u.Host = net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
		u.Path = "/" + c.ServiceName
		if c.ServiceName == "" {
			q.Set("sid", c.Database)
		}
	}
	for k, v := range map[string]string{"protocol": c.Protocol, "charset": c.Charset, "prefix": c.Prefix, "schema_prefix": c.SchemaPrefix, "schema": c.CurrentSchema, "server_version": c.ServerVersion, "load_balance": c.LoadBalance, "lib_dir": c.LibDir} {
		if v != "" {
			q.Set(k, v)
		}
	}
	q.Set("edition", c.Edition)
	for k, v := range map[string]int{"connect_timeout": c.ConnectTimeout, "retry_count": c.RetryCount, "retry_delay": c.RetryDelay, "transport_connect_timeout": c.TransportConnectTimeout, "expire_time": c.ExpireTime, "max_name_len": cmp.Or(c.MaxNameLen, 30)} {
		q.Set(k, strconv.Itoa(v))
	}
	if c.SkipSessionVars {
		q.Set("skip_session_vars", "true")
	}
	if c.BlobAsStream {
		q.Set("blob_as_stream", "true")
	}
	if c.ExternalAuth {
		q.Set("external_auth", "true")
	}
	for k, v := range c.SessionVars {
		q.Set("var."+k, v)
	}
	for k, v := range c.Session {
		q.Set("session."+k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ParseURL accepts oracle://user:password@host:port/service and ?sid= or
// ?tns= alternatives. Credentials in a malformed URL never appear in errors.
func ParseURL(raw string) (Config, error) { return DefaultConfig().withURL(raw) }

func (c Config) withURL(raw string) (Config, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "oracle" || u.Fragment != "" || u.Opaque != "" {
		return Config{}, errors.New("oracle: invalid Oracle URL")
	}
	if u.User != nil {
		c.Username = u.User.Username()
		c.Password, _ = u.User.Password()
	}
	if u.Hostname() != "" {
		c.Host = u.Hostname()
		c.TNS = ""
	}
	if u.Port() != "" {
		c.Port, err = strconv.Atoi(u.Port())
		if err != nil {
			return Config{}, errors.New("oracle: invalid port")
		}
	}
	if path := strings.TrimPrefix(u.Path, "/"); path != "" {
		c.ServiceName = path
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Config{}, errors.New("oracle: invalid URL parameters")
	}
	if q.Has("sid") {
		c.ServiceName = ""
	}
	strs := map[string]*string{"tns": &c.TNS, "sid": &c.Database, "protocol": &c.Protocol, "charset": &c.Charset, "prefix": &c.Prefix, "schema_prefix": &c.SchemaPrefix, "schema": &c.CurrentSchema, "server_version": &c.ServerVersion, "edition": &c.Edition, "load_balance": &c.LoadBalance, "lib_dir": &c.LibDir}
	ints := map[string]*int{"connect_timeout": &c.ConnectTimeout, "retry_count": &c.RetryCount, "retry_delay": &c.RetryDelay, "transport_connect_timeout": &c.TransportConnectTimeout, "expire_time": &c.ExpireTime, "max_name_len": &c.MaxNameLen}
	for k, vs := range q {
		if len(vs) != 1 {
			return Config{}, errors.New("oracle: duplicate URL parameter")
		}
		v := vs[0]
		switch {
		case strs[k] != nil:
			*strs[k] = v
		case ints[k] != nil:
			*ints[k], err = strconv.Atoi(v)
		case k == "blob_as_stream":
			c.BlobAsStream, err = strconv.ParseBool(v)
		case k == "external_auth":
			c.ExternalAuth, err = strconv.ParseBool(v)
		case k == "skip_session_vars":
			c.SkipSessionVars, err = strconv.ParseBool(v)
		case strings.HasPrefix(k, "var."):
			if c.SessionVars == nil {
				c.SessionVars = map[string]string{}
			}
			c.SessionVars[k[4:]] = v
		case strings.HasPrefix(k, "session."):
			if c.Session == nil {
				c.Session = map[string]string{}
			}
			c.Session[k[8:]] = v
		default:
			return Config{}, errors.New("oracle: unknown URL parameter")
		}
		if err != nil {
			return Config{}, fmt.Errorf("oracle: invalid %s", k)
		}
	}
	return c, nil
}
