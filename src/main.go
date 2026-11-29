package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/static"
	cloudapi "github.com/lyrarma/cloud-api/src/api"
	cloudconfig "github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/storage"
	"github.com/lyrarma/cloud-api/src/uploadgateway"
	"github.com/lyrarma/cloud-api/src/webui"
)

// newRouter creates the HTTP application and mounts the cloud storage routes.
func newRouter(cfg cloudconfig.Config, application *fiber.App) *fiber.App {
	serverConfig := cfg.Server()
	webConfig := cfg.Web()
	app := fiber.New(fiber.Config{
		ReadTimeout:                  serverConfig.ReadTimeout(),
		WriteTimeout:                 serverConfig.WriteTimeout(),
		BodyLimit:                    int(cfg.Uploads().LegacyMaxBytes) + (1 << 20),
		StreamRequestBody:            true,
		DisablePreParseMultipartForm: true,
	})

	app.Get("/static/*", static.New(webConfig.StaticDir()))
	app.Get("/icons/*", static.New(webConfig.IconsDir()))

	app.Get("/service-worker.js", func(c fiber.Ctx) error {
		return c.SendFile(filepath.Join(webConfig.StaticDir(), "service-worker.js"))
	})
	app.Get("/manifest.json", func(c fiber.Ctx) error {
		return c.SendFile(filepath.Join(webConfig.StaticDir(), "manifest.json"))
	})
	app.Get("/favicon.ico", func(c fiber.Ctx) error {
		return c.SendFile(filepath.Join(webConfig.IconsDir(), "favicon.ico"))
	})

	if cfg.Uploads().GatewayURL != "" {
		app.Use(uploadgateway.Prefix, func(c fiber.Ctx) error {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"error": "upload gateway must be handled by Nginx"})
		})
	}

	app.Use("/", application)

	return app
}

// newCloudApplication initializes the storage API and web interface.
func newCloudApplication(cfg cloudconfig.Config, logger *slog.Logger) (*cloudapi.API, *fiber.App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cloudAPI, err := cloudapi.New(cfg, logger)
	if err != nil {
		return nil, nil, err
	}

	initialized := false
	defer func() {
		if !initialized {
			cloudAPI.Close()
		}
	}()

	logger.Info("startup: loading web interface")
	webConfig := cfg.Web()
	sessionConfig := cfg.Session()
	jwtConfig := cfg.JWT()
	_, err = webui.New(cloudAPI.App(), webui.Config{
		TemplatesDir:     webConfig.TemplatesDir(),
		TranslationsFile: webConfig.TranslationsFile(),
		AuthCookieName:   sessionConfig.CookieName(),
		CookiePath:       sessionConfig.CookiePath(),
		CookieHTTPOnly:   sessionConfig.CookieHTTPOnly(),
		CookieSecure:     sessionConfig.CookieSecure(),
		CookieSameSite:   sessionConfig.CookieSameSite(),
		TokenTTL:         jwtConfig.TokenTTL(),
		BetaTestKey:      cfg.BetaTestKey(),
		MaxUploadSize:    cfg.UserLimits().HardMaxFileBytes(),
	}, logger)
	if err != nil {
		return nil, nil, err
	}

	initialized = true
	return cloudAPI, newRouter(cfg, cloudAPI.App()), nil
}

func main() {
	checkConfig := flag.Bool("check-config", false, "Validate configuration and exit")
	checkHealth := flag.Bool("check-health", false, "Check the configured HTTP server and exit")
	healthPID := flag.Int("health-pid", 0, "Require the health endpoint to belong to this PID")
	nginxConfig := flag.String("print-nginx-upload-config", "", "Print upload gateway configuration for http or server context and exit")
	checkStorage := flag.Bool("check-storage", false, "Probe quarantine S3 read access without changing objects or connecting to databases")
	storageUploadID := flag.String("storage-upload-id", "", "PUT upload session ID to probe; defaults to a random nonexistent key")
	flag.Parse()
	if *storageUploadID != "" && !*checkStorage {
		slog.Error("--storage-upload-id requires --check-storage")
		os.Exit(2)
	}
	if *checkStorage {
		if err := checkUploadStorage(*storageUploadID, os.Stdout); err != nil {
			slog.LogAttrs(context.Background(), slog.LevelError, "storage access check failed; no objects were changed", storage.ErrorLogAttrs(err)...)
			os.Exit(1)
		}
		return
	}
	if *nginxConfig != "" {
		if err := printNginxConfig(*nginxConfig); err != nil {
			slog.Error("cannot render Nginx configuration", "err", err)
			os.Exit(1)
		}
		return
	}
	if *checkConfig || *checkHealth {
		cfg, err := cloudconfig.Load()
		if err == nil && *checkHealth {
			err = checkServerHealth(cfg.Server().Address(), *healthPID)
		}
		if err != nil {
			slog.Error("application check failed", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("application stopped", "err", err)
		os.Exit(1)
	}
}

// run drains HTTP requests before stopping background workers and closing databases.
func run() error {
	slog.Info("startup: loading configuration")
	cfg, err := cloudconfig.Load()
	if err != nil {
		return err
	}

	configureRuntime(cfg.RuntimeMemoryBytes(), slog.Default())
	cloudAPI, app, err := newCloudApplication(cfg, slog.Default())
	if err != nil {
		return err
	}
	defer cloudAPI.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	slog.Info("startup: opening HTTP listener", "address", cfg.Server().Address())
	stopped := make(chan error, 1)
	go func() {
		stopped <- app.Listen(cfg.Server().Address())
	}()

	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		stop()
		slog.Info("shutting down server...")
		if err := app.ShutdownWithTimeout(30 * time.Second); err != nil {
			return fmt.Errorf("server shutdown: %w", err)
		}
		return <-stopped
	}
}

// printNginxConfig does not connect to databases or S3 or print configuration secrets.
func printNginxConfig(context string) error {
	cfg, err := cloudconfig.Load()
	if err != nil {
		return err
	}
	storage := cfg.Storage()
	gateway, err := uploadgateway.New(cfg.Uploads().GatewayURL, storage.Endpoint(), storage.QuarantineBucket(), storage.UsePathStyle())
	if err != nil {
		return err
	}
	rendered, err := gateway.NginxConfig(context)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(os.Stdout, rendered)
	return err
}

// configureRuntime limits Go-managed memory; external utilities need separate OS limits.
func configureRuntime(memoryBytes int64, logger *slog.Logger) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(memoryBytes)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	logger.Info("startup: Go runtime memory target", "limit_bytes", debug.SetMemoryLimit(-1), "external_processes_included", false)
}
