package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
)

type DBTX interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Store struct {
	db                DBTX
	pool              *pgxpool.Pool
	enrichmentFactory investigations.EnrichmentFactory
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{db: pool, pool: pool}
}

func (s *Store) WithEnrichmentFactory(factory investigations.EnrichmentFactory) *Store {
	s.enrichmentFactory = factory
	return s
}

func newTransactionalStore(tx pgx.Tx, factories ...investigations.EnrichmentFactory) *Store {
	var factory investigations.EnrichmentFactory
	if len(factories) > 0 {
		factory = factories[0]
	}
	return &Store{db: tx, enrichmentFactory: factory}
}

func (s *Store) WithinTransaction(
	ctx context.Context,
	fn func(*Store) error,
) error {
	return s.withinTransaction(ctx, pgx.TxOptions{}, fn)
}

func (s *Store) withinTransaction(
	ctx context.Context,
	options pgx.TxOptions,
	fn func(*Store) error,
) error {
	if s.pool == nil {
		return errors.New("nested transactions are not supported")
	}
	if fn == nil {
		return errors.New("transaction callback is required")
	}

	tx, err := s.pool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(newTransactionalStore(tx, s.enrichmentFactory)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

func (s *Store) withinCandidateSnapshot(ctx context.Context, fn func(*Store) error) error {
	var err error
	for range 3 {
		err = s.withinTransaction(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, fn)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || (dbErr.Code != "40001" && dbErr.Code != "40P01") {
			return err
		}
	}
	return err
}
