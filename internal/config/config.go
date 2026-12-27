package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const appDirName = "wherare"

// ServerConfig is stored next to the server database. It contains no secrets.
type ServerConfig struct {
	Listen      string   `toml:"listen"`
	GroupName   string   `toml:"group_name"`
	SessionDays int      `toml:"session_days"`
	TLSNames    []string `toml:"tls_names,omitempty"`
}

func DefaultServerConfig() ServerConfig {
	return ServerConfig{
		Listen:      "0.0.0.0:7443",
		GroupName:   "Wherare",
		SessionDays: 30,
	}
}

func DefaultDataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(base, appDirName, "server"), nil
}

func DataDir(flag string) (string, error) {
	if strings.TrimSpace(flag) != "" {
		return filepath.Abs(flag)
	}
	return DefaultDataDir()
}

func ServerConfigPath(dataDir string) string { return filepath.Join(dataDir, "config.toml") }

func LoadServerConfig(dataDir string) (ServerConfig, error) {
	cfg := DefaultServerConfig()
	path := ServerConfigPath(dataDir)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return cfg, fmt.Errorf("load server config: %w", err)
	}
	if cfg.SessionDays <= 0 {
		cfg.SessionDays = 30
	}
	return cfg, nil
}

func SaveServerConfig(dataDir string, cfg ServerConfig) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeTOML(ServerConfigPath(dataDir), cfg, 0o600)
}

// ClientServer is one joined server. Paths are relative to the client config
// directory unless absolute.
type ClientServer struct {
	URL         string `toml:"url"`
	CAFile      string `toml:"ca_file"`
	Fingerprint string `toml:"fingerprint"`
	Username    string `toml:"username,omitempty"`
}

type ClientConfig struct {
	DefaultServer string                  `toml:"default_server,omitempty"`
	Servers       map[string]ClientServer `toml:"servers"`
}

func defaultClientConfig() ClientConfig {
	return ClientConfig{Servers: map[string]ClientServer{}}
}

func DefaultClientConfigPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, appDirName, "config.toml"), nil
}

func ClientConfigPath(flag string) (string, error) {
	if strings.TrimSpace(flag) != "" {
		return filepath.Abs(flag)
	}
	return DefaultClientConfigPath()
}

func LoadClientConfig(path string) (ClientConfig, error) {
	cfg := defaultClientConfig()
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return cfg, fmt.Errorf("load client config: %w", err)
	}
	if cfg.Servers == nil {
		cfg.Servers = map[string]ClientServer{}
	}
	return cfg, nil
}

func SaveClientConfig(path string, cfg ClientConfig) error {
	if cfg.Servers == nil {
		cfg.Servers = map[string]ClientServer{}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeTOML(path, cfg, 0o600)
}

type TokenStore struct {
	Tokens map[string]string `toml:"tokens"`
}

func TokenStorePath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "tokens.toml")
}

func LoadTokenStore(path string) (TokenStore, error) {
	store := TokenStore{Tokens: map[string]string{}}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store, nil
		}
		return store, err
	}
	if _, err := toml.DecodeFile(path, &store); err != nil {
		return store, fmt.Errorf("load token store: %w", err)
	}
	if store.Tokens == nil {
		store.Tokens = map[string]string{}
	}
	return store, nil
}

func SaveTokenStore(path string, store TokenStore) error {
	if store.Tokens == nil {
		store.Tokens = map[string]string{}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeTOML(path, store, 0o600)
}

func writeTOML(path string, value any, mode os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if err := toml.NewEncoder(f).Encode(value); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ResolvePath resolves a path recorded in the client config.
func ResolvePath(configPath, value string) string {
	if filepath.IsAbs(value) {
		return value
	}
	return filepath.Join(filepath.Dir(configPath), value)
}
