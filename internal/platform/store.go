package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Service struct {
	pool               *pgxpool.Pool
	log                *slog.Logger
	objects            *objectAccess
	runtimeMu          sync.RWMutex
	runtimeConfigMu    sync.Mutex
	runtimes           []RuntimeBinding
	imageBuilders      []ImageBuilder
	vmStore            string
	vmBindings         map[vmBindingKey]RuntimeBinding
	repositoryProbe    *repositoryProbeClient
	repositorySecrets  map[string]RepositorySecretSource
	fetchPolicies      string
	fetchExchange      func(context.Context, remoteReadRequest, io.Writer) error
	checkpointInterval int
	browserProviders   map[string]browserProvider
}

func Open(ctx context.Context, dsn string, logger *slog.Logger) (*Service, error) {
	if dsn == "" {
		return nil, errors.New("RUNISLE_DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, errors.New("invalid database connection configuration")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("database connection check failed")
	}
	return &Service{pool: pool, log: logger}, nil
}

func (s *Service) Close() {
	s.pool.Close()
	if s.objects != nil {
		if err := s.objects.backend.close(); err != nil {
			s.log.Error("object store close failed", "error_type", fmt.Sprintf("%T", err))
		}
	}
}

func (s *Service) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Service) transaction(ctx context.Context, apply func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollbackContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := tx.Rollback(rollbackContext); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			s.log.Error("database rollback failed", "error_type", fmt.Sprintf("%T", err))
		}
	}()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) Migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	versions := make([]string, 0, len(files))
	for _, file := range files {
		versions = append(versions, strings.TrimPrefix(file, "migrations/"))
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(4839529650996871935)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version text PRIMARY KEY, sha256 bytea NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		var unknown bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE NOT (version=ANY($1::text[])))`, versions).Scan(&unknown); err != nil {
			return err
		}
		if unknown {
			return errors.New("database has migrations not known to this version of RunIsle")
		}
		for i, file := range files {
			data, err := migrations.ReadFile(file)
			if err != nil {
				return err
			}
			version := versions[i]
			digest := sha256.Sum256(data)
			var matches bool
			err = tx.QueryRow(ctx, `SELECT sha256 = $2 FROM schema_migrations WHERE version=$1`, version, digest[:]).Scan(&matches)
			if err == nil && !matches {
				return fmt.Errorf("migration checksum changed: %s", version)
			}
			if err == nil {
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if _, err := tx.Exec(ctx, string(data)); err != nil {
				return fmt.Errorf("apply migration %s: %w", version, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version, sha256) VALUES ($1, $2)`, version, digest[:]); err != nil {
				return err
			}
		}
		return nil
	})
}

func NewID(prefix string) string { return prefix + "_" + strings.ToLower(rand.Text()) }
