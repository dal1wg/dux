// Package config loads master and minion configuration with strict decoding
// and layered precedence: built-in defaults, config file, explicit environment
// overrides, then command-line flags.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dux/internal/store"
)

// Valid master roles from the architecture baseline.
const (
	RoleAll        = "all"
	RoleAPI        = "api"
	RoleController = "controller"
	RoleWorker     = "worker"
	RoleGateway    = "gateway"
)

// Sentinel errors.
var (
	ErrUnknownField = errors.New("config: unknown field")
	ErrInvalid      = errors.New("config: invalid value")
)

// Config is the master configuration.
type Config struct {
	Server   ServerConfig   `json:"server"`
	Database DatabaseConfig `json:"database"`
	Auth     AuthConfig     `json:"auth"`
	Gateway  GatewayConfig  `json:"gateway"`
	Worker   WorkerConfig   `json:"worker"`
	Features FeatureConfig  `json:"features"`
}

// WorkerConfig controls the workflow worker role.
type WorkerConfig struct {
	Owner                    string `json:"owner"`
	LeaseSeconds             int    `json:"lease_seconds"`
	PollIntervalMilliseconds int    `json:"poll_interval_ms"`
	RetryDelayMilliseconds   int    `json:"retry_delay_ms"`
}

// GatewayConfig controls the Minion-facing mTLS gRPC gateway. When listen is
// empty the gateway listener is not started (useful for API-only dev runs).
type GatewayConfig struct {
	ID                       string `json:"id"`
	Listen                   string `json:"listen"`
	CertFile                 string `json:"cert_file"`
	KeyFile                  string `json:"key_file"`
	ClientCAFile             string `json:"client_ca_file"`
	HeartbeatIntervalSeconds int    `json:"heartbeat_interval_seconds"`
	OfflineTimeoutSeconds    int    `json:"offline_timeout_seconds"`
}

// AuthConfig controls browser session cookies and lifetimes.
type AuthConfig struct {
	CookieSecure       bool `json:"cookie_secure"`
	SessionIdleMinutes int  `json:"session_idle_minutes"`
	SessionMaxHours    int  `json:"session_max_hours"`
}

// ServerConfig controls the master process.
type ServerConfig struct {
	Role            string `json:"role"`
	Listen          string `json:"listen"`
	ShutdownTimeout int    `json:"shutdown_timeout_seconds"`
}

// DatabaseConfig describes the metadata database. The DSN (which contains
// credentials) is referenced by file, never stored inline in config.
type DatabaseConfig struct {
	Driver                   string `json:"driver"`
	DSNFile                  string `json:"dsn_file"`
	MaxOpenConns             int    `json:"max_open_conns"`
	MaxIdleConns             int    `json:"max_idle_conns"`
	ConnMaxLifetimeSeconds   int    `json:"conn_max_lifetime_seconds"`
	ConnMaxIdleTimeSeconds   int    `json:"conn_max_idle_time_seconds"`
}

// FeatureConfig holds capability switches surfaced in /system/status. The
// design requires later stages to stay closed by default.
type FeatureConfig struct {
	Discovery   bool `json:"discovery"`
	Monitoring  bool `json:"monitoring"`
	Deployment  bool `json:"deployment"`
	Operations  bool `json:"operations"`
	Data        bool `json:"data"`
	Automation  bool `json:"automation"`
	SelfService bool `json:"self_service"`
}

// Default returns the built-in safe defaults.
func Default() Config {
	return Config{
		Server: ServerConfig{
			Role:            RoleAll,
			Listen:          "127.0.0.1:8080",
			ShutdownTimeout: 10,
		},
		Auth: AuthConfig{
			CookieSecure:       true,
			SessionIdleMinutes: 30,
			SessionMaxHours:    8,
		},
		Gateway: GatewayConfig{
			ID:                       "gateway-1",
			HeartbeatIntervalSeconds: 30,
			OfflineTimeoutSeconds:    90,
		},
		Worker: WorkerConfig{
			Owner:                    "worker-1",
			LeaseSeconds:             30,
			PollIntervalMilliseconds: 250,
			RetryDelayMilliseconds:   250,
		},
		Features: FeatureConfig{
			Discovery: true,
		},
	}
}

// LoadOptions controls configuration loading.
type LoadOptions struct {
	Path     string
	RoleFlag string
	// LookupEnv defaults to os.LookupEnv.
	LookupEnv func(string) (string, bool)
}

// Load merges defaults, an optional JSON config file, environment variables
// (DUX_*) and the explicit --role flag. The returned Config is validated.
func Load(opts LoadOptions) (Config, error) {
	cfg := Default()
	if opts.Path != "" {
		fileCfg, err := readStrictJSONFile(opts.Path, cfg)
		if err != nil {
			return Config{}, err
		}
		cfg = fileCfg
	}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if err := applyEnv(&cfg, lookup); err != nil {
		return Config{}, err
	}
	if role := strings.TrimSpace(opts.RoleFlag); role != "" {
		cfg.Server.Role = role
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func readStrictJSONFile(path string, defaults Config) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	// Start from defaults so absent sections keep their default values, but
	// unknown fields anywhere are rejected.
	if err := decodeStrict(raw, &defaults); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return defaults, nil
}

// DecodeStrict decodes a single JSON object into dst, rejecting unknown fields
// and trailing content. It is exported for minion config loading.
func DecodeStrict(raw []byte, dst any) error {
	return decodeStrict(raw, dst)
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if isUnknownFieldError(err) {
			return fmt.Errorf("%w: %v", ErrUnknownField, err)
		}
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values are not allowed")
		}
		return err
	}
	return nil
}

func isUnknownFieldError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "unknown field")
}

func applyEnv(cfg *Config, lookup func(string) (string, bool)) error {
	setString := func(key string, dst *string) {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			*dst = strings.TrimSpace(v)
		}
	}
	setString("DUX_SERVER_ROLE", &cfg.Server.Role)
	setString("DUX_SERVER_LISTEN", &cfg.Server.Listen)
	setString("DUX_DATABASE_DRIVER", &cfg.Database.Driver)
	setString("DUX_DATABASE_DSN_FILE", &cfg.Database.DSNFile)
	setString("DUX_GATEWAY_ID", &cfg.Gateway.ID)
	setString("DUX_GATEWAY_LISTEN", &cfg.Gateway.Listen)
	setString("DUX_GATEWAY_CERT_FILE", &cfg.Gateway.CertFile)
	setString("DUX_GATEWAY_KEY_FILE", &cfg.Gateway.KeyFile)
	setString("DUX_GATEWAY_CLIENT_CA_FILE", &cfg.Gateway.ClientCAFile)

	setInt := func(key string, dst *int) error {
		v, ok := lookup(key)
		if !ok || strings.TrimSpace(v) == "" {
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("%w: %s must be an integer", ErrInvalid, key)
		}
		*dst = n
		return nil
	}
	if err := setInt("DUX_SERVER_SHUTDOWN_TIMEOUT_SECONDS", &cfg.Server.ShutdownTimeout); err != nil {
		return err
	}
	if err := setInt("DUX_DATABASE_MAX_OPEN_CONNS", &cfg.Database.MaxOpenConns); err != nil {
		return err
	}
	if err := setInt("DUX_DATABASE_MAX_IDLE_CONNS", &cfg.Database.MaxIdleConns); err != nil {
		return err
	}
	if err := setInt("DUX_DATABASE_CONN_MAX_LIFETIME_SECONDS", &cfg.Database.ConnMaxLifetimeSeconds); err != nil {
		return err
	}
	if err := setInt("DUX_DATABASE_CONN_MAX_IDLE_TIME_SECONDS", &cfg.Database.ConnMaxIdleTimeSeconds); err != nil {
		return err
	}
	if err := setInt("DUX_AUTH_SESSION_IDLE_MINUTES", &cfg.Auth.SessionIdleMinutes); err != nil {
		return err
	}
	if err := setInt("DUX_AUTH_SESSION_MAX_HOURS", &cfg.Auth.SessionMaxHours); err != nil {
		return err
	}
	if err := setInt("DUX_GATEWAY_HEARTBEAT_INTERVAL_SECONDS", &cfg.Gateway.HeartbeatIntervalSeconds); err != nil {
		return err
	}
	if err := setInt("DUX_GATEWAY_OFFLINE_TIMEOUT_SECONDS", &cfg.Gateway.OfflineTimeoutSeconds); err != nil {
		return err
	}
	setBool := func(key string, dst *bool) error {
		v, ok := lookup(key)
		if !ok || strings.TrimSpace(v) == "" {
			return nil
		}
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("%w: %s must be a boolean", ErrInvalid, key)
		}
		*dst = b
		return nil
	}
	if err := setBool("DUX_AUTH_COOKIE_SECURE", &cfg.Auth.CookieSecure); err != nil {
		return err
	}
	for key, dst := range map[string]*bool{
		"DUX_FEATURES_DISCOVERY":    &cfg.Features.Discovery,
		"DUX_FEATURES_MONITORING":   &cfg.Features.Monitoring,
		"DUX_FEATURES_DEPLOYMENT":   &cfg.Features.Deployment,
		"DUX_FEATURES_OPERATIONS":   &cfg.Features.Operations,
		"DUX_FEATURES_DATA":         &cfg.Features.Data,
		"DUX_FEATURES_AUTOMATION":   &cfg.Features.Automation,
		"DUX_FEATURES_SELF_SERVICE": &cfg.Features.SelfService,
	} {
		if err := setBool(key, dst); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks role, listen address, feature switches and database config.
func (c Config) Validate() error {
	if err := ValidateRole(c.Server.Role); err != nil {
		return err
	}
	if strings.TrimSpace(c.Server.Listen) == "" {
		return fmt.Errorf("%w: server.listen is required", ErrInvalid)
	}
	if c.Server.ShutdownTimeout < 0 {
		return fmt.Errorf("%w: server.shutdown_timeout_seconds must not be negative", ErrInvalid)
	}
	if c.Database.MaxOpenConns < 0 || c.Database.MaxIdleConns < 0 ||
		c.Database.ConnMaxLifetimeSeconds < 0 || c.Database.ConnMaxIdleTimeSeconds < 0 {
		return fmt.Errorf("%w: database pool settings must not be negative", ErrInvalid)
	}
	if c.Auth.SessionIdleMinutes < 0 || c.Auth.SessionMaxHours < 0 {
		return fmt.Errorf("%w: auth session lifetimes must not be negative", ErrInvalid)
	}
	if c.Gateway.HeartbeatIntervalSeconds < 0 || c.Gateway.OfflineTimeoutSeconds < 0 {
		return fmt.Errorf("%w: gateway timings must not be negative", ErrInvalid)
	}
	if c.Worker.LeaseSeconds < 0 || c.Worker.PollIntervalMilliseconds < 0 || c.Worker.RetryDelayMilliseconds < 0 {
		return fmt.Errorf("%w: worker timings must not be negative", ErrInvalid)
	}
	if strings.TrimSpace(c.Gateway.Listen) != "" {
		if strings.TrimSpace(c.Gateway.CertFile) == "" || strings.TrimSpace(c.Gateway.KeyFile) == "" || strings.TrimSpace(c.Gateway.ClientCAFile) == "" {
			return fmt.Errorf("%w: gateway.listen requires cert_file, key_file and client_ca_file", ErrInvalid)
		}
	}
	if _, err := store.ParseDriver(c.Database.Driver); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if strings.TrimSpace(c.Database.DSNFile) == "" {
		return fmt.Errorf("%w: database.dsn_file is required (credentials use a file reference)", ErrInvalid)
	}
	return nil
}

// ValidateRole accepts only the five documented roles.
func ValidateRole(raw string) error {
	switch raw {
	case RoleAll, RoleAPI, RoleController, RoleWorker, RoleGateway:
		return nil
	case "":
		return fmt.Errorf("%w: server.role is required", ErrInvalid)
	default:
		return fmt.Errorf("%w: unknown role %q (expected all|api|controller|worker|gateway)", ErrInvalid, raw)
	}
}

// StoreConfig resolves the DSN file (checking restrictive permissions on
// POSIX systems) into a store.Config.
func (c DatabaseConfig) StoreConfig() (store.Config, error) {
	driver, err := store.ParseDriver(c.Driver)
	if err != nil {
		return store.Config{}, err
	}
	dsn, err := ReadSecretFile(c.DSNFile)
	if err != nil {
		return store.Config{}, err
	}
	return store.Config{
		Driver:          driver,
		DSN:             dsn,
		MaxOpenConns:    c.MaxOpenConns,
		MaxIdleConns:    c.MaxIdleConns,
		ConnMaxLifetime: time.Duration(c.ConnMaxLifetimeSeconds) * time.Second,
		ConnMaxIdleTime: time.Duration(c.ConnMaxIdleTimeSeconds) * time.Second,
	}, nil
}

// ReadSecretFile reads a credential-bearing file reference. On POSIX the file
// must not be accessible by group or others; on Windows ACLs are left to the
// deployment. Secrets are never included in error messages.
func ReadSecretFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%w: secret file path is required", ErrInvalid)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat secret file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: secret file %s must be a regular file", ErrInvalid, path)
	}
	if info.Size() > 64*1024 {
		return "", fmt.Errorf("%w: secret file %s is too large", ErrInvalid, path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w: secret file %s must not be accessible by group or others (mode %o)", ErrInvalid, path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read secret file %s: %w", path, err)
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", fmt.Errorf("%w: secret file %s is empty", ErrInvalid, path)
	}
	return value, nil
}

// MinionConfig is the local Minion configuration. It deliberately has no
// database fields: the minion never holds platform metadata credentials.
type MinionConfig struct {
	HostID       string   `json:"host_id"`
	GatewayAddr  string   `json:"gateway_addr"`
	StatePath    string   `json:"state_path"`
	AllowedRoots []string `json:"allowed_roots"`
	Capabilities []string `json:"capabilities"`
	CertFile     string   `json:"cert_file"`
	KeyFile      string   `json:"key_file"`
	CAFile       string   `json:"ca_file"`
}

// DefaultMinion returns safe minion defaults.
func DefaultMinion() MinionConfig {
	return MinionConfig{
		StatePath:    "/var/lib/dux-minion/state.db",
		Capabilities: []string{"discovery"},
	}
}

// LoadMinion loads and validates a minion config file.
func LoadMinion(opts LoadOptions) (MinionConfig, error) {
	cfg := DefaultMinion()
	if opts.Path != "" {
		raw, err := os.ReadFile(opts.Path)
		if err != nil {
			return MinionConfig{}, fmt.Errorf("read minion config %s: %w", opts.Path, err)
		}
		if err := decodeStrict(raw, &cfg); err != nil {
			return MinionConfig{}, fmt.Errorf("parse minion config %s: %w", opts.Path, err)
		}
	}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	for key, dst := range map[string]*string{
		"DUX_MINION_HOST_ID":      &cfg.HostID,
		"DUX_MINION_GATEWAY_ADDR": &cfg.GatewayAddr,
		"DUX_MINION_STATE_PATH":   &cfg.StatePath,
		"DUX_MINION_CERT_FILE":    &cfg.CertFile,
		"DUX_MINION_KEY_FILE":     &cfg.KeyFile,
		"DUX_MINION_CA_FILE":      &cfg.CAFile,
	} {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			*dst = strings.TrimSpace(v)
		}
	}
	if err := cfg.Validate(); err != nil {
		return MinionConfig{}, err
	}
	return cfg, nil
}

// Validate checks required minion fields.
func (m MinionConfig) Validate() error {
	if strings.TrimSpace(m.HostID) == "" {
		return fmt.Errorf("%w: minion host_id is required", ErrInvalid)
	}
	if strings.TrimSpace(m.GatewayAddr) == "" {
		return fmt.Errorf("%w: minion gateway_addr is required", ErrInvalid)
	}
	if strings.TrimSpace(m.StatePath) == "" {
		return fmt.Errorf("%w: minion state_path is required", ErrInvalid)
	}
	for _, root := range m.AllowedRoots {
		if strings.TrimSpace(root) == "" {
			return fmt.Errorf("%w: minion allowed_roots must not contain empty entries", ErrInvalid)
		}
	}
	return nil
}
