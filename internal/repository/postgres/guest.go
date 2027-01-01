package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/OurNeZt/ournezt-core/internal/platform/apperror"
	"github.com/OurNeZt/ournezt-core/internal/repository"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type planningDB interface {
	Begin(context.Context) (pgx.Tx, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type guestTransactionKey struct{}

func guestTx(ctx context.Context) pgx.Tx {
	tx, _ := ctx.Value(guestTransactionKey{}).(pgx.Tx)
	return tx
}

func (r Repository) db(ctx context.Context) planningDB {
	if tx := guestTx(ctx); tx != nil {
		return tx
	}
	return r.pool
}

// The same transaction owns authorization, the optimistic version check, and
// all domain work, including nested checklist transactions (pgx savepoints).
func runGuest(ctx context.Context, tx pgx.Tx, plan repository.GuestPlan, fn repository.GuestOperation) error {
	if _, err := tx.Exec(ctx, `SELECT set_config('ournezt.guest',$1,true)`, plan.FamilyID); err != nil {
		return err
	}
	return fn(context.WithValue(ctx, guestTransactionKey{}, tx), plan)
}

const guestFields = `family_id::text, family_id::text || '.' || revision::text, example, expires_at, absolute_expires_at, idle_seconds`

func scanGuest(row pgx.Row) (p repository.GuestPlan, err error) {
	err = row.Scan(&p.FamilyID, &p.Version, &p.Example, &p.Expires, &p.Absolute, &p.IdleSeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		err = apperror.ErrUnauthenticated
	}
	return
}

func (r Repository) CreateGuest(ctx context.Context, hash string, example bool, policy repository.GuestPolicy, seed repository.GuestOperation) (p repository.GuestPlan, err error) {
	if !policy.Valid() || hash == "" {
		return p, apperror.ErrInvalidArgument
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize admission across replicas. Expired rows still count until purged.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(6847921309)`); err != nil {
		return p, err
	}
	var full bool
	if err = tx.QueryRow(ctx, `SELECT count(*) >= $1 FROM guest_plans`, policy.Capacity).Scan(&full); err != nil {
		return p, err
	}
	if full {
		return p, apperror.ErrQuotaExceeded
	}
	p, err = scanGuest(tx.QueryRow(ctx, `WITH added AS (
 INSERT INTO families(name,family_type) VALUES ('Guest plan','single') RETURNING id)
 INSERT INTO guest_plans(family_id,token_hash,example,idle_seconds,expires_at,absolute_expires_at)
 SELECT id,$1,$2,$3::bigint,now()+$3::bigint*interval '1 second',now()+$4::bigint*interval '1 second' FROM added
 RETURNING `+guestFields, hash, example, int64(policy.Idle/time.Second), int64(policy.Maximum/time.Second)))
	if err != nil {
		return p, err
	}
	if err = runGuest(ctx, tx, p, seed); err != nil {
		return p, err
	}
	return p, tx.Commit(ctx)
}

func (r Repository) WithGuest(ctx context.Context, hash, version string, action repository.GuestAction, fn repository.GuestOperation) (p repository.GuestPlan, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p, err = scanGuest(tx.QueryRow(ctx, `SELECT `+guestFields+` FROM guest_plans WHERE token_hash=$1 FOR UPDATE`, hash))
	if err != nil {
		return p, err
	}
	// Check the database clock after acquiring the lock, even after contention.
	var active bool
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp() < $1::timestamptz`, p.Expires).Scan(&active); err != nil {
		return p, err
	}
	if !active {
		return p, apperror.ErrUnauthenticated
	}
	if action != repository.GuestResolve && version != p.Version {
		return p, repository.ErrStaleGuest
	}
	switch action {
	case repository.GuestResolve:
		p, err = scanGuest(tx.QueryRow(ctx, `UPDATE guest_plans SET expires_at=LEAST(absolute_expires_at,clock_timestamp()+idle_seconds*interval '1 second') WHERE family_id=$1 RETURNING `+guestFields, p.FamilyID))
	case repository.GuestClear:
		_, err = tx.Exec(ctx, `DELETE FROM families WHERE id=$1`, p.FamilyID)
	case repository.GuestRead, repository.GuestWrite:
		err = runGuest(ctx, tx, p, fn)
		if err == nil && action == repository.GuestWrite {
			_, err = tx.Exec(ctx, `UPDATE guest_plans SET revision=revision+1 WHERE family_id=$1`, p.FamilyID)
		}
	default:
		return p, apperror.ErrInvalidArgument
	}
	if err != nil {
		return p, err
	}
	return p, tx.Commit(ctx)
}

const GuestBatchSize = 25

func (r Repository) CleanupGuests(ctx context.Context, batch int) (int64, error) {
	if batch < 1 || batch > GuestBatchSize {
		return 0, fmt.Errorf("invalid guest cleanup batch")
	}
	tag, err := r.pool.Exec(ctx, `WITH expired AS (
 SELECT family_id FROM guest_plans WHERE expires_at<=now()
 ORDER BY expires_at,family_id LIMIT $1 FOR UPDATE SKIP LOCKED)
 DELETE FROM families USING expired WHERE families.id=expired.family_id`, batch)
	return tag.RowsAffected(), err
}
