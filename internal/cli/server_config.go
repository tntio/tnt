package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/project"
	"gopkg.in/yaml.v3"
)

// ServerConfig is the YAML configuration of `tnt server`.
//
// Every server option lives in this file: the command line only names the
// file, with --config, or reads the default file. Fields left out take the
// defaults in DefaultServerConfig. Unknown fields are rejected, so a typo
// fails at startup instead of being silently ignored.
type ServerConfig struct {
	// Server holds where the platform API listens and which gateway it
	// hands to machines and clients.
	Server ServerSection `yaml:"server"`
	// Database holds the MySQL/TiDB database the platform serves.
	Database DatabaseSection `yaml:"database"`
	// Blocks holds the object store for block packs and manifests.
	Blocks BlocksSection `yaml:"blocks"`
	// Logging holds the request log switch.
	Logging LoggingSection `yaml:"logging"`
	// Quotas holds the limits on what ordinary projects may create.
	Quotas QuotasSection `yaml:"quotas"`

	// maxBlockSizeBytes is the parsed form of Quotas.MaxBlockSize;
	// zero means no extra limit.
	maxBlockSizeBytes int64
}

// ServerSection is the network part of the configuration.
type ServerSection struct {
	// Address is where the platform API listens. Port 0 asks the
	// operating system for a free port.
	Address string `yaml:"address"`
	// Gateway is the gateway address the platform hands to machines and
	// clients.
	Gateway string `yaml:"gateway"`
}

// DatabaseSection is the platform database configuration.
type DatabaseSection struct {
	// DSN is the MySQL/TiDB DSN to serve, or "@/path/to/file" to read
	// the DSN from a file.
	DSN string `yaml:"dsn"`
}

// BlocksSection is the block storage configuration.
type BlocksSection struct {
	// Repository is the object store for block packs and manifests:
	// "s3://bucket" or "http://host:port/bucket". Empty means blocks are
	// not configured.
	Repository string `yaml:"repository"`
}

// LoggingSection is the logging configuration.
type LoggingSection struct {
	// Requests says whether to log every request. Omitted means true.
	// It is a pointer so an omitted field can be told apart from an
	// explicit false.
	Requests *bool `yaml:"requests"`
}

// QuotasSection is the limits on what ordinary projects may create.
//
// The system project is never limited. Zero or an omitted field means no
// limit.
type QuotasSection struct {
	// MaxProjects is the most ordinary projects the server may hold.
	MaxProjects int `yaml:"max_projects"`
	// MaxBlocksPerProject is the most blocks one project may own.
	MaxBlocksPerProject int `yaml:"max_blocks_per_project"`
	// MaxBlockSize is the largest size a block may be created or
	// resized to, such as 100G. Empty or "0" leaves only the built-in
	// 16T maximum.
	MaxBlockSize string `yaml:"max_block_size"`
}

// RequestLogEnabled reports whether the server should log requests.
func (c ServerConfig) RequestLogEnabled() bool {
	return c.Logging.Requests == nil || *c.Logging.Requests
}

// MaxBlockSizeBytes returns the configured block size limit in bytes, or
// zero when there is no extra limit.
func (c ServerConfig) MaxBlockSizeBytes() int64 {
	return c.maxBlockSizeBytes
}

// DefaultServerConfig returns the values used when the file leaves a field
// out.
func DefaultServerConfig() ServerConfig {
	return ServerConfig{
		Server: ServerSection{
			Address: DefaultServerAddr,
			Gateway: DefaultGatewayAddr,
		},
		Database: DatabaseSection{
			DSN: platform.DefaultStateDSN,
		},
	}
}

// DefaultServerConfigPath returns the configuration file `tnt server`
// reads when --config is not given.
//
// It sits next to the client's config.json, so $TNT_CONFIG_DIR and
// $XDG_CONFIG_HOME move both, and the fallback is
// ~/.config/tnt/server.yaml.
func DefaultServerConfigPath() string {
	return filepath.Join(filepath.Dir(project.DefaultConfigPath()), "server.yaml")
}

// LoadServerConfig reads the server configuration from path and fills in
// the defaults for omitted fields.
func LoadServerConfig(path string) (ServerConfig, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return ServerConfig{}, errors.New("the configuration file path is empty")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return ServerConfig{}, fmt.Errorf("read the configuration file: %w", err)
	}

	cfg := DefaultServerConfig()
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return ServerConfig{}, fmt.Errorf("parse the configuration file %s: %w", path, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return ServerConfig{}, fmt.Errorf("parse the configuration file %s: expected a single YAML document", path)
	} else if !errors.Is(err, io.EOF) {
		return ServerConfig{}, fmt.Errorf("parse the configuration file %s: %w", path, err)
	}

	cfg.Server.Address = strings.TrimSpace(cfg.Server.Address)
	if cfg.Server.Address == "" {
		cfg.Server.Address = DefaultServerAddr
	}
	cfg.Server.Gateway = strings.TrimSpace(cfg.Server.Gateway)
	if cfg.Server.Gateway == "" {
		cfg.Server.Gateway = DefaultGatewayAddr
	}
	cfg.Database.DSN = strings.TrimSpace(cfg.Database.DSN)
	if cfg.Database.DSN == "" {
		cfg.Database.DSN = platform.DefaultStateDSN
	}
	cfg.Blocks.Repository = strings.TrimSpace(cfg.Blocks.Repository)
	cfg.Quotas.MaxBlockSize = strings.TrimSpace(cfg.Quotas.MaxBlockSize)
	if cfg.Quotas.MaxProjects < 0 {
		return ServerConfig{}, fmt.Errorf("parse the configuration file %s: quotas.max_projects cannot be negative", path)
	}
	if cfg.Quotas.MaxBlocksPerProject < 0 {
		return ServerConfig{}, fmt.Errorf("parse the configuration file %s: quotas.max_blocks_per_project cannot be negative", path)
	}
	if cfg.Quotas.MaxBlockSize != "" && cfg.Quotas.MaxBlockSize != "0" {
		size, err := api.ParseBlockSize(cfg.Quotas.MaxBlockSize)
		if err != nil {
			return ServerConfig{}, fmt.Errorf("parse the configuration file %s: quotas.max_block_size: %w", path, err)
		}
		cfg.maxBlockSizeBytes = size
	}
	return cfg, nil
}

// defaultServerConfigYAML is the configuration written by
// `tnt server service install` when the operator does not bring one.
const defaultServerConfigYAML = `# tnt server configuration.
#
# This file is the only place tnt server reads its options from:
#
#   tnt server --config /path/to/server.yaml
#
# Without --config, tnt server reads ~/.config/tnt/server.yaml.
# Every field is optional; the value shown is the default.

server:
  # Address the platform API listens on. Port 0 asks the operating system
  # for a free port.
  address: 127.0.0.1:8080

  # Gateway address the platform hands to machines and clients.
  gateway: 127.0.0.1:8443

database:
  # MySQL/TiDB DSN of the platform database. Prefix it with @ to read the
  # DSN from a file: dsn: "@/run/credentials/tnt-server/state-dsn".
  dsn: root@tcp(127.0.0.1:4000)/tnt

blocks:
  # Object store for block packs and manifests: s3://bucket or
  # http://host:port/bucket. Empty means blocks are not configured.
  repository: ""

logging:
  # false turns the request log off.
  requests: true

quotas:
  # Limits for ordinary projects; the system project is never limited.
  # Zero or empty means no limit.

  # Most projects the server may hold.
  max_projects: 0

  # Most blocks one project may own (create and fork).
  max_blocks_per_project: 0

  # Largest size a project may create or resize a block to, such as 100G.
  # Empty or 0 leaves only the built-in 16T maximum.
  max_block_size: ""
`

// WriteDefaultServerConfig writes the annotated default configuration to
// path. The file holds the database DSN, so it is readable only by its
// owner.
func WriteDefaultServerConfig(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the configuration directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(defaultServerConfigYAML), 0o600); err != nil {
		return fmt.Errorf("write the configuration file: %w", err)
	}
	return nil
}
