package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/OurNeZt/ournezt-core/internal/domain"
	"github.com/OurNeZt/ournezt-core/internal/platform/apperror"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) Repository {
	return Repository{pool: pool}
}

func (r Repository) hasFamilyAccess(ctx context.Context, userID domain.ID, familyID domain.ID) (bool, error) {
	if strings.TrimSpace(string(userID)) == "" || strings.TrimSpace(string(familyID)) == "" {
		return false, apperror.ErrInvalidArgument
	}

	var exists bool
	err := r.db(ctx).QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM planning_members
			WHERE family_id = $1::uuid AND user_id = $2::uuid
		)
	`, string(familyID), string(userID)).Scan(&exists)
	if err != nil {
		return false, normalizeError(err)
	}
	return exists, nil
}

func (r Repository) assertFamilyWriter(ctx context.Context, userID domain.ID, familyID domain.ID) error {
	if strings.TrimSpace(string(userID)) == "" || strings.TrimSpace(string(familyID)) == "" {
		return apperror.ErrInvalidArgument
	}

	var hasWriterRole bool
	err := r.db(ctx).QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM planning_members
			WHERE family_id = $1::uuid
			  AND user_id = $2::uuid
			  AND role IN ('owner', 'admin', 'member')
		)
	`, string(familyID), string(userID)).Scan(&hasWriterRole)
	if err != nil {
		return normalizeError(err)
	}

	if !hasWriterRole {
		return apperror.ErrForbidden
	}

	return nil
}

func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return apperror.ErrNotFound
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code == "P0001" && pgErr.ConstraintName == "resource_quota" {
			return fmt.Errorf("%w: %s", apperror.ErrQuotaExceeded, pgErr.Message)
		}
		if pgErr.Code == "23514" && strings.HasPrefix(pgErr.ConstraintName, "limits_") {
			return fmt.Errorf("%w: persisted input exceeds %s", apperror.ErrInvalidArgument, pgErr.ConstraintName)
		}
		switch pgErr.Code {
		case "23505": // unique_violation
			return apperror.ErrConflict
		case "22P02", // invalid_text_representation, usually bad UUID casts
			"23502", // not_null_violation
			"23503", // foreign_key_violation
			"23514": // check_violation
			return apperror.ErrInvalidArgument
		}
	}

	return err
}

func optionalDateString(t *time.Time) interface{} {
	if t == nil {
		return nil
	}
	return t.Format("2006-01-02")
}

func parseOptionalDate(v sql.NullString) *time.Time {
	if !v.Valid || strings.TrimSpace(v.String) == "" {
		return nil
	}
	parsed, err := time.Parse("2006-01-02", v.String)
	if err != nil {
		return nil
	}
	return &parsed
}
