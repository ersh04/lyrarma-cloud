package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/models"
)

// EnsureUserProfile creates a cloud user profile or returns the existing one
func (s *SQLStore) EnsureUserProfile(profile models.UserProfile) (models.UserProfile, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.EnsureUserProfileContext(ctx, profile)
}

// EnsureUserProfileContext initializes the cloud profile using the request context.
func (s *SQLStore) EnsureUserProfileContext(ctx context.Context, profile models.UserProfile) (models.UserProfile, error) {
	_, err := s.db.Exec(
		ctx,
		insertUserProfileSQL,
		profile.ID,
		profile.CreatedAt,
	)
	if err != nil {
		return models.UserProfile{}, fmt.Errorf("create user profile: %w", err)
	}

	var stored models.UserProfile
	err = s.db.QueryRow(ctx, selectUserProfileSQL, profile.ID).
		Scan(&stored.ID, &stored.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.UserProfile{}, ErrUserNotFound
	}
	if err != nil {
		return models.UserProfile{}, fmt.Errorf("find user profile: %w", err)
	}
	return stored, nil
}
