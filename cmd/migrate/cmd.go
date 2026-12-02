package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/urfave/cli/v2"
	"go.uber.org/fx"

	"github.com/webitel/im-thread-service/cmd/server"
	"github.com/webitel/im-thread-service/config"
	"github.com/webitel/im-thread-service/migrations"
)

func CMD() *cli.Command {
	return &cli.Command{
		Name:    "migrate",
		Aliases: []string{"m"},
		Usage:   "Execute database migrations",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "config_file",
				Usage: "Path to the configuration file",
			},
		},
		Action: func(c *cli.Context) error {
			cfg, err := config.LoadMigrateConfig()
			if err != nil {
				return err
			}

			app := fx.New(
				fx.Provide(
					func() *config.Config { return cfg },
					server.ProvideLogger,
				),
				fx.Invoke(func(cfg *config.Config, log *slog.Logger, _ fx.Lifecycle) error {
					m := NewMigrator(cfg, log)
					if err := m.Run(c.Context); err != nil {
						return err
					}

					return nil
				}),
				fx.NopLogger,
			)

			return app.Start(c.Context)
		},
	}
}

type migrator struct {
	cfg *config.Config
	log *slog.Logger
}

func NewMigrator(cfg *config.Config, log *slog.Logger) *migrator {
	return &migrator{
		cfg: cfg,
		log: log,
	}
}

func (m *migrator) Run(ctx context.Context) error {
	conf, err := pgxpool.ParseConfig(m.cfg.Postgres.DSN)
	if err != nil {
		return err
	}

	db := stdlib.OpenDB(*conf.ConnConfig)
	defer db.Close()

	goose.SetLogger(newLogger(m.log))
	goose.SetVerbose(true)

	provider, err := newProvider(db)
	if err != nil {
		return err
	}

	res, err := provider.Up(ctx)
	if err != nil {
		return err
	}

	for _, r := range res {
		if r.Error != nil {
			m.log.Error("unable to apply migration", "err", r.Error)
		} else {
			m.log.Info("applied migration")
		}
	}

	return nil
}

// newProvider builds the goose provider the migrate command runs: embedded
// migrations, the service's version table and out-of-order apply (a migration
// merged with an older version than the newest applied one still runs).
func newProvider(db *sql.DB, opts ...goose.ProviderOption) (*goose.Provider, error) {
	store, err := database.NewStore(database.DialectPostgres, "im_thread_schema_version")
	if err != nil {
		return nil, err
	}

	opts = append([]goose.ProviderOption{
		goose.WithStore(store),
		goose.WithAllowOutofOrder(true),
	}, opts...)

	return goose.NewProvider(goose.Dialect(""), db, migrations.EmbedMigrations, opts...)
}

type migrateLogger struct {
	log *slog.Logger
}

func newLogger(log *slog.Logger) *migrateLogger {
	return &migrateLogger{log: log}
}

func (l *migrateLogger) Printf(format string, args ...any) {
	l.log.Info(fmt.Sprintf(format, args...))
}

func (l *migrateLogger) Fatalf(format string, args ...any) {
	l.log.Error(fmt.Sprintf(format, args...))
}
