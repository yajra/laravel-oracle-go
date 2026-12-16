package oracle

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
)

// Package installs a fresh Service on every registration. It never owns a pool.
type Package struct{ configure []func(*Config) }

var _ laravel.Package = (*Package)(nil)

func New(configure ...func(*Config)) *Package {
	return &Package{configure: slices.Clone(configure)}
}

// Configure lets DB_CONNECTION=oracle use the PHP package's DB_* variables.
// Laravel resolves the default connection before calling Package.Register.
// Install this callback in Options.Configure only when using that convention.
func Configure(cfg *config.Config, env *config.Env) {
	if cfg.Database.Default != "oracle" {
		return
	}
	if _, ok := cfg.Database.Connections["oracle"]; ok {
		return
	}
	conn := cfg.Database.Connection
	if conn.URL == "" {
		conn.URL = "oracle:"
	}
	if cfg.Database.Connections == nil {
		cfg.Database.Connections = make(map[string]config.Connection)
	} else {
		cfg.Database.Connections = maps.Clone(cfg.Database.Connections)
	}
	cfg.Database.Connections["oracle"] = conn
}

// Register reads the application's final configuration, leaving non-Oracle
// connections alone. An explicit URL overrides the corresponding DB_* values.
func (p *Package) Register(app *laravel.Registrar) error {
	database := &app.Config().Database
	env := app.Env()
	base := FromEnv(env)
	settings := func(raw string) (Config, error) {
		c := base.clone()
		if raw != "" {
			var err error
			c, err = c.withURL(raw)
			if err != nil {
				return Config{}, err
			}
		}
		for _, change := range p.configure {
			change(&c)
		}
		if err := c.validateGrammar(); err != nil {
			return Config{}, err
		}
		if _, err := c.SessionSQL(); err != nil {
			return Config{}, err
		}
		return c.clone(), nil
	}
	normalize := func(raw *string) (Config, error) {
		c, err := settings(*raw)
		if err != nil {
			return Config{}, err
		}
		*raw, err = c.URL()
		return c, err
	}
	resolve := func(conn *config.Connection) (Config, error) {
		if !isOracle(conn.URL) {
			return settings("")
		}
		writer, err := normalize(&conn.URL)
		if err != nil {
			return Config{}, err
		}
		// Laravel opens full replica and writer URLs independently.
		// Schema tools and the public Config must use the actual writer.
		if isOracle(conn.WriteURL) {
			if writer, err = normalize(&conn.WriteURL); err != nil {
				return Config{}, err
			}
		}
		conn.ReadHosts = slices.Clone(conn.ReadHosts)
		for i, h := range conn.ReadHosts {
			if isOracle(h) {
				if _, err = normalize(&conn.ReadHosts[i]); err != nil {
					return Config{}, err
				}
			}
		}
		return writer, nil
	}
	c, err := resolve(&database.Connection)
	if err != nil {
		return err
	}
	database.Connections = maps.Clone(database.Connections)
	named := map[string]Config{}
	for key, conn := range database.Connections {
		if !isOracle(conn.URL) {
			continue
		}
		if key == database.Default {
			database.Connections[key] = database.Connection
			named[key] = c
			continue
		}
		cfg, err := resolve(&conn)
		if err != nil {
			return err
		}
		database.Connections[key] = conn
		named[key] = cfg
	}
	app.Services(&Service{config: c, named: named})
	return nil
}

func isOracle(raw string) bool {
	scheme, _, ok := strings.Cut(raw, ":")
	return ok && strings.EqualFold(scheme, "oracle")
}

// Service is the immutable SQL configuration for one application.
type Service struct {
	config Config
	named  map[string]Config
}

func (s Service) String() string   { return s.config.String() }
func (s Service) GoString() string { return s.String() }

type connectionKey struct{}
type selectedConnection struct {
	pool    *sql.DB
	service *Service
}

// From finds the package installed in the request or job context and
// preserves the SQL settings of a pool selected by Service.Connection.
func From(ctx context.Context) *Service {
	if selected, ok := ctx.Value(connectionKey{}).(selectedConnection); ok && db.From(ctx).Pool() == selected.pool {
		return selected.service
	}
	return laravel.ServicesOf[*Service](ctx)
}

// Config returns a copy so a request cannot alter another request's settings.
func (s *Service) Config() Config { return s.config.clone() }

// Connection returns the configuration and context for a named Oracle pool.
// If that pool has an active transaction, keep the transaction.
func (s *Service) Connection(ctx context.Context, name string) (context.Context, *Service, error) {
	c, ok := s.named[name]
	if !ok {
		return ctx, nil, errors.New("oracle: unknown Oracle connection")
	}
	conn := db.From(db.Connection(ctx, name)).Within(ctx)
	service := &Service{config: c, named: s.named}
	ctx = context.WithValue(conn.Context(ctx), connectionKey{}, selectedConnection{conn.Pool(), service})
	return ctx, service, nil
}

func (s *Service) Table(name string) Query { return s.config.Table(name) }

// Open is the standalone counterpart of registration. Call Close on the
// returned database and pass conn.Context(ctx) to queries and transactions.
func Open(c Config, driver db.Driver) (*db.DB, error) {
	raw, err := c.URL()
	if err != nil {
		return nil, err
	}
	return db.Open(db.Config{URL: raw}, driver)
}
