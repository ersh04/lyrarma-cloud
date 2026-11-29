// Package api assembles the cloud storage HTTP API.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/handlers"
	"github.com/lyrarma/cloud-api/src/middleware"
	"github.com/lyrarma/cloud-api/src/scanner"
	"github.com/lyrarma/cloud-api/src/services"
	"github.com/lyrarma/cloud-api/src/storage"
)

// API groups the HTTP routes and data stores.
type API struct {
	store       *storage.SQLStore
	userStore   *storage.UserStore
	s3Store     *storage.S3Store
	maintenance *services.Maintenance
	uploads     *services.UploadService
	scanner     *scanner.Service
	app         *fiber.App
}

// New connects PostgreSQL and S3, creates the API and registers its routes.
func New(cfg config.Config, logger *slog.Logger) (*API, error) {
	if logger == nil {
		logger = slog.Default()
	}

	startup, cancelStartup := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelStartup()
	storageConfig := cfg.Storage()
	limits := cfg.UserLimits()
	logger.Info("startup: preparing cloud PostgreSQL schema")
	store, err := storage.New(storageConfig.DataDir(), cfg.DatabaseURL())
	if err != nil {
		return nil, fmt.Errorf("initialize cloud PostgreSQL: %w", err)
	}
	logger.Info("startup: preparing users PostgreSQL schema")
	userStore, err := storage.NewUserStore(
		cfg.UsersDatabaseURL(),
		limits.DefaultPlan(),
		limits.PlanNames(),
	)
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("initialize users PostgreSQL: %w", err)
	}
	logger.Info("startup: reconciling user profiles")
	if err := storage.ReconcileUserProfiles(startup, store, userStore); err != nil {
		userStore.Close()
		store.Close()
		return nil, err
	}

	logger.Info("startup: configuring S3 client")
	fileStore, err := storage.NewS3Store(startup, storage.S3StoreConfig{
		Bucket:           storageConfig.Bucket(),
		QuarantineBucket: storageConfig.QuarantineBucket(),
		Region:           storageConfig.Region(),
		Endpoint:         storageConfig.Endpoint(),
		AccessKeyID:      storageConfig.AccessKeyID(),
		SecretAccessKey:  storageConfig.SecretAccessKey(),
		UsePathStyle:     storageConfig.UsePathStyle(),
		UploadGatewayURL: cfg.Uploads().GatewayURL,
	})
	if err != nil {
		userStore.Close()
		store.Close()
		return nil, err
	}

	logger.Info("startup: starting background workers")
	scannerService := scanner.New(store, fileStore, cfg.Scanner(), logger)
	if err := scannerService.Start(context.Background()); err != nil {
		userStore.Close()
		store.Close()
		return nil, err
	}

	uploads := services.NewUploadService(store, fileStore, userStore, limits, cfg.Uploads())
	maintenance := services.NewMaintenance(uploads, store, fileStore, logger)
	maintenance.Start(context.Background())
	api := &API{
		uploads: uploads, maintenance: maintenance,
		store:     store,
		userStore: userStore,
		s3Store:   fileStore,
		scanner:   scannerService,
		app:       fiber.New(fiber.Config{BodyLimit: int(cfg.Uploads().LegacyMaxBytes) + (1 << 20), StreamRequestBody: true, DisablePreParseMultipartForm: true, ReadTimeout: cfg.Server().ReadTimeout(), WriteTimeout: cfg.Server().WriteTimeout()}),
	}
	api.registerRoutes(cfg, logger)
	return api, nil
}

// Close stops background workers and closes PostgreSQL connections.
func (a *API) Close() {
	if a != nil {
		a.maintenance.Close()
		a.scanner.Close()
		a.store.Close()
		a.userStore.Close()
	}
}

// App returns the Fiber application with registered API routes.
func (a *API) App() *fiber.App {
	return a.app
}

// registerRoutes registers authentication, file, folder and information routes.
func (a *API) registerRoutes(cfg config.Config, logger *slog.Logger) {
	jwtConfig := cfg.JWT()
	limits := cfg.UserLimits()
	authHandler := handlers.NewAuthHandler(
		a.store,
		a.userStore,
		jwtConfig,
		cfg.BetaTestKey(),
		limits.DefaultPlan(),
		cfg.PostControllerURL(),
		cfg.PostControllerToken(),
		cfg.RegistrationConfirmationURL(),
		logger,
	)
	fileHandler := handlers.NewFileHandler(a.store, a.s3Store, logger, a.uploads)
	folderHandler := handlers.NewFolderHandler(a.store, a.s3Store, logger, cfg.Uploads().CleanupGrace)
	infoHandler := handlers.NewInfoHandler(a.store, a.userStore, limits, logger)
	requireAuth := middleware.RequireAuth(jwtConfig.Secret())

	// Service health check.
	a.app.Get("/health", func(c fiber.Ctx) error {
		c.Set("X-Lyrarma-PID", strconv.Itoa(os.Getpid()))
		c.Set("Content-Type", "application/json")
		return c.Status(fiber.StatusOK).SendString(`{"status":"ok"}`)
	})

	api := a.app.Group("/api", func(c fiber.Ctx) error {
		if strings.HasSuffix(c.Path(), "/download") {
			return c.Next()
		}
		ctx, cancel := context.WithTimeout(c.Context(), cfg.Uploads().OperationTimeout)
		defer cancel()
		c.SetContext(ctx)
		return c.Next()
	})

	// Authentication routes.
	api.Post("/auth/register", limiter.New(limiter.Config{Max: 10, Expiration: time.Minute}), authHandler.Register)
	api.Get("/auth/confirm-registration", authHandler.ConfirmRegistration)
	api.Post("/auth/login", limiter.New(limiter.Config{Max: 30, Expiration: time.Minute}), authHandler.Login)

	// File management routes.
	api.Get("/files", requireAuth, fileHandler.FileList)
	api.Post("/files/upload", requireAuth, fileHandler.UploadFile)
	api.Post("/files/uploads", requireAuth, limiter.New(limiter.Config{Max: 30, Expiration: time.Minute, KeyGenerator: func(c fiber.Ctx) string { return middleware.UserIDFromContext(c.Context()) }}), fileHandler.CreateUpload)
	api.Post("/files/uploads/:id/parts/:number", requireAuth, fileHandler.SignUploadPart)
	api.Get("/files/uploads/:id/parts", requireAuth, fileHandler.UploadedParts)
	api.Get("/files/uploads/:id", requireAuth, fileHandler.UploadInfo)
	api.Post("/files/uploads/:id/complete", requireAuth, fileHandler.CompleteUpload)
	api.Delete("/files/uploads/:id", requireAuth, fileHandler.AbortUpload)
	api.Get("/files/:fileID/download", requireAuth, fileHandler.DownloadFile)
	api.Get("/files/:fileID/info", requireAuth, fileHandler.FileInfo)
	api.Delete("/files/:fileIDs", requireAuth, fileHandler.DeleteFiles)
	api.Get("/files/:fileID/change_permission/:isPublic",
		requireAuth, fileHandler.ChangeFilePermission)
	api.Get("/public/files/:fileID/download", fileHandler.DownloadPublicFile)
	api.Get("/public/files/:fileID/info", fileHandler.GetPublicFileInfo)

	// Folder management routes.
	api.Get("/folders", requireAuth, folderHandler.List)
	api.Post("/folders/create", requireAuth, folderHandler.Create)
	api.Post("/folders/:folderID/change_permission/:isPublic",
		requireAuth, folderHandler.ChangeFolderPermission)
	api.Delete("/folders/:folderID", requireAuth, folderHandler.Delete)
	api.Get("/public/folders/:folderID/info", folderHandler.GetPublicFolderInfo)
	api.Get("/public/folders/:folderID/download", folderHandler.DownloadPublicFolder)

	// Limit information routes.
	api.Get("/info/max_upload_size", infoHandler.MaxUploadSizeHandler)
	api.Get("/info/limits", requireAuth, infoHandler.UserLimitsHandler)
}
