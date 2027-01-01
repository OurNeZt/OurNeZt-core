package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/OurNeZt/ournezt-core/internal/authlimit"
	"github.com/OurNeZt/ournezt-core/internal/repository"
)

type Config struct {
	Guest                     repository.GuestPolicy
	transportError            error
	AppEnv                    string
	GRPCAddr                  string
	GRPCTLSCertFile           string
	GRPCTLSKeyFile            string
	GRPCAllowInsecure         bool
	DatabaseURL               string
	BootstrapAdminEmail       string
	BootstrapAdminPassword    string
	BootstrapAdminDisplayName string
	ShutdownTimeout           time.Duration
	SessionTokenBytes         int
	SessionTTL                time.Duration
	PasswordMemoryKB          uint32
	PasswordIterations        uint32
	PasswordParallelism       uint8
	AuthLimits                authlimit.Config
}

func Load() Config {
	return Config{
		Guest:                     guestPolicy(),
		transportError:            transportBooleanError("GRPC_ALLOW_INSECURE"),
		AppEnv:                    env("APP_ENV", "development"),
		GRPCAddr:                  env("GRPC_ADDR", ":50051"),
		GRPCTLSCertFile:           env("GRPC_TLS_CERT_FILE", ""),
		GRPCTLSKeyFile:            env("GRPC_TLS_KEY_FILE", ""),
		GRPCAllowInsecure:         envBool("GRPC_ALLOW_INSECURE"),
		DatabaseURL:               env("DATABASE_URL", ""),
		BootstrapAdminEmail:       env("BOOTSTRAP_ADMIN_EMAIL", ""),
		BootstrapAdminPassword:    os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"),
		BootstrapAdminDisplayName: env("BOOTSTRAP_ADMIN_DISPLAY_NAME", "Bootstrap Admin"),
		ShutdownTimeout:           envDuration("SHUTDOWN_TIMEOUT", 10*time.Second),
		SessionTokenBytes:         envInt("SESSION_TOKEN_BYTES", 32),
		SessionTTL:                envDuration("SESSION_TTL", 24*time.Hour),
		PasswordMemoryKB:          uint32(envInt("PASSWORD_MEMORY_KB", 64*1024)),
		PasswordIterations:        uint32(envInt("PASSWORD_ITERATIONS", 3)),
		PasswordParallelism:       uint8(envInt("PASSWORD_PARALLELISM", 2)),
		AuthLimits: authlimit.Config{
			IPLimit:       envInt("AUTH_IP_LIMIT", 120),
			AccountLimit:  envInt("AUTH_ACCOUNT_LIMIT", 5),
			Window:        envDuration("AUTH_RATE_WINDOW", time.Minute),
			MaxConcurrent: envInt("AUTH_MAX_CONCURRENT", 2),
		},
	}
}

func (c Config) LogLevel() slog.Level {
	if strings.EqualFold(c.AppEnv, "development") {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envDuration(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envBool(key string) bool {
	value, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(os.Getenv(key))))
	return err == nil && value
}

// Unparseable explicit retention settings must never silently lengthen retention.
func guestPolicy() repository.GuestPolicy {
	idle, _ := time.ParseDuration(env("GUEST_IDLE_TTL", "168h"))
	maximum, _ := time.ParseDuration(env("GUEST_MAX_TTL", "720h"))
	capacity, _ := strconv.Atoi(env("GUEST_PLAN_LIMIT", "10000"))
	return repository.GuestPolicy{Idle: idle, Maximum: maximum, Capacity: capacity}
}
