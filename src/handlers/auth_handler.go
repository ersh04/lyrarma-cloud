package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/httpresponse"
	"github.com/lyrarma/cloud-api/src/middleware"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

const (
	registrationRequestTTL = 24 * time.Hour
)

type authUserStore interface {
	CreatePendingRegistration(models.PendingRegistration) error
	ConfirmRegistration(string) (models.User, error)
	GetUserByUsername(string) (models.User, error)
}

type authCloudStore interface {
	EnsureUserProfile(models.UserProfile) (models.UserProfile, error)
}

// AuthHandler handles user registration and sign-in
type AuthHandler struct {
	cloudStore                  authCloudStore
	userStore                   authUserStore
	jwt                         config.JWTConfig
	registrationKey             string
	defaultPlan                 string
	postControllerURL           string
	postControllerToken         string
	registrationConfirmationURL string
	logger                      *slog.Logger
}

// NewAuthHandler creates an authentication handler with the provided dependencies
func NewAuthHandler(
	cloudStore *storage.SQLStore,
	userStore *storage.UserStore,
	jwtConfig config.JWTConfig,
	registrationKey string,
	defaultPlan string,
	postControllerURL string,
	postControllerToken string,
	registrationConfirmationURL string,
	logger *slog.Logger,
) *AuthHandler {
	return &AuthHandler{
		cloudStore:                  cloudStore,
		userStore:                   userStore,
		jwt:                         jwtConfig,
		registrationKey:             registrationKey,
		defaultPlan:                 defaultPlan,
		postControllerURL:           postControllerURL,
		postControllerToken:         postControllerToken,
		registrationConfirmationURL: registrationConfirmationURL,
		logger:                      logger,
	}
}

// Register creates a pending registration for a new user, requiring confirmation via a registration key
func (h *AuthHandler) Register(c fiber.Ctx) {
	var request models.RegisterRequest
	if err := decodeUploadJSON(c, &request); err != nil {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "invalid_body", "invalid JSON")
		return
	}

	if h.registrationKey != "" && !equalRegistrationKey(request.BetaKey, h.registrationKey) {
		httpresponse.WriteError(c, fiber.StatusForbidden, "invalid_beta_key", "invalid registration key")
		return
	}

	if !request.PrivacyPolicyAccepted || !request.IDPolicyAccepted {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "policies_not_accepted", "both policies must be accepted")
		return
	}
	request.Username = strings.TrimSpace(request.Username)
	request.Email = strings.ToLower(strings.TrimSpace(request.Email))
	if len(request.Username) < 3 || len(request.Username) > 128 {
		httpresponse.WriteError(
			c,
			fiber.StatusBadRequest,
			"validation_error",
			"username must contain between 3 and 128 bytes",
		)
		return
	}
	if len(request.Password) < 8 || len(request.Password) > 72 {
		httpresponse.WriteError(
			c,
			fiber.StatusBadRequest,
			"validation_error",
			"password must contain between 8 and 72 bytes",
		)
		return
	}
	if !validEmail(request.Email) {
		httpresponse.WriteError(
			c,
			fiber.StatusBadRequest,
			"validation_error",
			"a valid email address is required",
		)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(request.Password), 12)
	if err != nil {
		h.logger.Error("bcrypt password hashing failed", "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	key, err := generateRegistrationKey()
	if err != nil {
		h.logger.Error("registration key generation failed", "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	now := time.Now().UTC()
	pending := models.PendingRegistration{
		Username: request.Username, Email: request.Email, PasswordHash: string(hash),
		Plan: []string{h.defaultPlan}, ConfirmationKey: key,
		CreatedAt: now, ExpiresAt: now.Add(registrationRequestTTL),
	}
	if err := h.createPendingRegistration(c.Context(), pending); err != nil {
		if errors.Is(err, storage.ErrUserAlreadyExists) {
			httpresponse.WriteError(
				c,
				fiber.StatusConflict,
				"user_exists",
				"a user or pending registration with this name already exists",
			)
			return
		}
		if errors.Is(err, storage.ErrEmailAlreadyUsed) {
			httpresponse.WriteError(
				c,
				fiber.StatusConflict,
				"email_exists",
				"a user or pending registration with this email already exists",
			)
			return
		}
		h.logger.Error("pending registration creation failed", "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	if h.postControllerURL != "" {
		if err := h.sendRegistrationEmail(c.Context(), pending.Email, pending.ConfirmationKey, c.Get("Accept-Language")); err != nil {
			h.logger.Error("registration email delivery failed", "error_type", "delivery_error")
			httpresponse.WriteError(c, 502, "email_delivery_failed", "registration saved; confirmation email could not be delivered")
			return
		}
	}
	h.logger.Info("registration request created", "username", pending.Username)
	httpresponse.WriteJSON(c, fiber.StatusCreated, models.SuccessResponse{Message: "registration pending confirmation"})
}

// SendRegistrationKey sends one email response without exposing transport credentials.
func (h *AuthHandler) SendRegistrationKey(c fiber.Ctx, email, confirmationKey string) {
	if err := h.sendRegistrationEmail(c.Context(), email, confirmationKey, c.Get("Accept-Language")); err != nil {
		httpresponse.WriteError(c, 500, "email_delivery_failed", "unable to send registration email")
		return
	}
	httpresponse.WriteJSON(c, 200, models.SuccessResponse{Message: "confirmation email sent"})
}

func (h *AuthHandler) sendRegistrationEmail(ctx context.Context, email, key, language string) error {
	payload, err := registrationEmailPayload(email, key, h.registrationConfirmationURL, language)
	if err != nil {
		return err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.postControllerURL, "/")+"/send-email", bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+h.postControllerToken)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("send confirmation email: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("email service returned status %d", response.StatusCode)
	}
	return nil
}

// ConfirmRegistration handles the confirmation of a pending registration using a registration key
func (h *AuthHandler) ConfirmRegistration(c fiber.Ctx) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set("Referrer-Policy", "no-referrer")
	user, err := h.confirmRegistration(c.Context(), c.Query("key"))
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrRegistrationNotFound):
			httpresponse.WriteError(c, fiber.StatusNotFound, "confirmation_invalid", "confirmation key not found or already used")
		case errors.Is(err, storage.ErrRegistrationExpired):
			httpresponse.WriteError(c, fiber.StatusNotFound, "confirmation_expired", "confirmation key has expired")
		case errors.Is(err, storage.ErrUserAlreadyExists), errors.Is(err, storage.ErrEmailAlreadyUsed):
			httpresponse.WriteError(c, fiber.StatusConflict, "confirmation_conflict", "an account with this username or email already exists")
		default:
			h.logger.Error("registration confirmation failed", "err", err)
			httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		}
		return
	}
	// The account is committed; a later login can retry cloud profile initialization
	profile, err := h.ensureUserProfile(c.Context(), models.UserProfile{ID: user.ID, CreatedAt: time.Now().UTC()})
	if err != nil {
		h.logger.Error("confirmed user profile initialization failed", "user_id", user.ID, "err", err)
		httpresponse.WriteError(c, fiber.StatusServiceUnavailable, "confirmation_session_failed", "account confirmed; please try signing in later")
		return
	}
	session, err := h.newLoginResponse(profile.ID)
	if err != nil {
		h.logger.Error("confirmed user session creation failed", "user_id", user.ID, "err", err)
		httpresponse.WriteError(c, fiber.StatusServiceUnavailable, "confirmation_session_failed", "account confirmed; please try signing in later")
		return
	}
	h.logger.Info("user registration confirmed", "user_id", user.ID)
	httpresponse.WriteJSON(c, fiber.StatusOK, models.RegistrationConfirmationResponse{LoginResponse: session, Username: user.Username})
}

func generateRegistrationKey() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

// Login validates credentials and issues a JWT
func (h *AuthHandler) Login(c fiber.Ctx) {
	var request models.LoginRequest
	if err := decodeUploadJSON(c, &request); err != nil {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "invalid_body", "invalid JSON")
		return
	}

	request.Username = strings.TrimSpace(request.Username)
	user, err := h.getUserByUsername(c.Context(), request.Username)
	if err != nil {
		if errors.Is(err, storage.ErrUserNotFound) {
			httpresponse.WriteError(
				c,
				fiber.StatusUnauthorized,
				"invalid_credentials",
				"invalid username or password",
			)
			return
		}
		h.logger.Error("user lookup failed", "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	if err := bcrypt.CompareHashAndPassword(
		[]byte(user.Password),
		[]byte(request.Password),
	); err != nil {
		httpresponse.WriteError(
			c,
			fiber.StatusUnauthorized,
			"invalid_credentials",
			"invalid username or password",
		)
		return
	}
	profile, err := h.ensureUserProfile(c.Context(), models.UserProfile{
		ID:        user.ID,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		h.logger.Error("cloud user profile lookup failed", "username", user.Username, "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	session, err := h.newLoginResponse(profile.ID)
	if err != nil {
		h.logger.Error("JWT signing failed", "err", err)
		httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	h.logger.Info("user signed in", "username", user.Username)
	httpresponse.WriteJSON(c, fiber.StatusOK, session)
}

func (h *AuthHandler) newLoginResponse(userID string) (models.LoginResponse, error) {
	now := time.Now().UTC()
	expiresAt := now.Add(h.jwt.TokenTTL())
	claims := middleware.Claims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "lyrarma-services-users",
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString([]byte(h.jwt.Secret()))
	if err != nil {
		return models.LoginResponse{}, err
	}
	return models.LoginResponse{
		Token:     tokenString,
		ExpiresAt: expiresAt,
	}, nil
}

func equalRegistrationKey(value, expected string) bool {
	if expected == "" || len(value) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(value), []byte(expected)) == 1
}

func validEmail(value string) bool {
	if value == "" || len(value) > 254 {
		return false
	}
	address, err := mail.ParseAddress(value)
	return err == nil && address.Address == value && strings.Contains(value, "@")
}

// Context-aware adapters preserve compatibility with existing injected account stores.
func (h *AuthHandler) createPendingRegistration(ctx context.Context, r models.PendingRegistration) error {
	if store, ok := h.userStore.(interface {
		CreatePendingRegistrationContext(context.Context, models.PendingRegistration) error
	}); ok {
		return store.CreatePendingRegistrationContext(ctx, r)
	}
	return h.userStore.CreatePendingRegistration(r)
}
func (h *AuthHandler) confirmRegistration(ctx context.Context, key string) (models.User, error) {
	if store, ok := h.userStore.(interface {
		ConfirmRegistrationContext(context.Context, string) (models.User, error)
	}); ok {
		return store.ConfirmRegistrationContext(ctx, key)
	}
	return h.userStore.ConfirmRegistration(key)
}
func (h *AuthHandler) getUserByUsername(ctx context.Context, name string) (models.User, error) {
	if store, ok := h.userStore.(interface {
		GetUserByUsernameContext(context.Context, string) (models.User, error)
	}); ok {
		return store.GetUserByUsernameContext(ctx, name)
	}
	return h.userStore.GetUserByUsername(name)
}
func (h *AuthHandler) ensureUserProfile(ctx context.Context, profile models.UserProfile) (models.UserProfile, error) {
	if store, ok := h.cloudStore.(interface {
		EnsureUserProfileContext(context.Context, models.UserProfile) (models.UserProfile, error)
	}); ok {
		return store.EnsureUserProfileContext(ctx, profile)
	}
	return h.cloudStore.EnsureUserProfile(profile)
}
