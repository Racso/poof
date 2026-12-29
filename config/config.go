package config

import (
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// --- Server config ---

type ServerConfig struct {
	APIPort        int    `toml:"api_port"`
	DataDir        string `toml:"data_dir"`
	PublicURL      string `toml:"public_url"`       // how the server is reachable from outside
	CaddyAdminURL  string `toml:"caddy_admin_url"`  // Caddy admin API URL (default: http://caddy-proxy:2019)
	CaddyStaticDir string `toml:"caddy_static_dir"` // glob-imported dir for manual Caddyfile snippets (default: /etc/caddy/conf.d)
	Token          string `toml:"token"`            // global API token (CLI → server)
}

func (c *ServerConfig) DBPath() string {
	return filepath.Join(c.DataDir, "poof.db")
}

func (c *ServerConfig) CaddyfilePath() string {
	return CaddyfilePath(c.DataDir)
}

// CaddyfilePath is the file Caddy starts from and Poof rewrites on every
// routing sync, so a Caddy restart or a manual `caddy reload` comes back to the
// routes Poof last applied. It sits in a directory of its own because Caddy
// must mount the directory, not the file: Poof replaces the file by rename, and
// a single-file bind mount keeps pointing at the replaced inode.
func CaddyfilePath(dataDir string) string {
	return filepath.Join(dataDir, "caddy", "Caddyfile")
}

// ContainerFlagsPath is a project's container flags file: extra `docker
// create` flags (memory and CPU limits, a read-only root filesystem, ...)
// added to every container Poof creates for the project. It is edited on the
// server only; no API endpoint reads or writes it, because a raw flag such as
// --privileged reaches the host. A missing file means no extra flags.
func ContainerFlagsPath(dataDir, project string) string {
	return filepath.Join(dataDir, "containers", project+".flags")
}

// CaddyConfigDir is where Poof's Caddy directory is mounted inside the Caddy
// container. The image's default command and the documented
// `docker exec -w /etc/caddy <container> caddy reload` both read
// CaddyConfigDir/Caddyfile; anywhere else, that file is the image's welcome
// page, and reloading it drops every route.
const CaddyConfigDir = "/etc/caddy"

// SnippetMountPoint is the empty directory Poof keeps beside its Caddyfile so
// that a snippet directory nested under CaddyConfigDir (the default,
// /etc/caddy/conf.d) can be mounted: Docker cannot create a mount point inside
// a read-only mount. ok is false when the snippet directory is elsewhere.
func SnippetMountPoint(dataDir, staticDir string) (path string, ok bool) {
	relative, err := filepath.Rel(CaddyConfigDir, staticDir)
	if err != nil || relative == "." || strings.HasPrefix(relative, "..") {
		return "", false
	}
	return filepath.Join(filepath.Dir(CaddyfilePath(dataDir)), relative), true
}

// PublicHost returns just the host[:port] portion of PublicURL.
func (c *ServerConfig) PublicHost() string {
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// LoadServer reads config from the first server config file found, then applies
// env var overrides. Search order:
//  1. $POOF_CONFIG
//  2. /etc/poof/poof.toml
func LoadServer() (*ServerConfig, error) {
	cfg := &ServerConfig{
		APIPort:        9000,
		DataDir:        "/var/lib/poof",
		CaddyAdminURL:  "http://caddy-proxy:2019",
		CaddyStaticDir: "/etc/caddy/conf.d",
	}
	path := ServerConfigPath()
	if path != "" {
		if _, err := toml.DecodeFile(path, cfg); err != nil {
			return nil, fmt.Errorf("reading config %s: %w", path, err)
		}
	}
	return cfg, nil
}

// ServerConfigPath returns the path to the server config file, or "" if none found.
func ServerConfigPath() string {
	if v := os.Getenv("POOF_CONFIG"); v != "" {
		return v
	}
	if _, err := os.Stat(serverConfigFile); err == nil {
		return serverConfigFile
	}
	return ""
}

// serverConfigFile is where the server's own config lives on a Poof! host. A
// variable so tests can point it elsewhere.
var serverConfigFile = "/etc/poof/poof.toml"

// LocalServerToken returns the global API token from the server's own config
// file, or "" when the file is missing, unreadable or has no token. A CLI on the
// server machine (server = "local") falls back to it, so `docker exec poof poof
// ...` keeps working after `poof update server` replaces the container: the
// server file is mounted, the client config inside the container is not.
func LocalServerToken() string {
	var sc ServerConfig
	if _, err := toml.DecodeFile(serverConfigFile, &sc); err != nil {
		return ""
	}
	return sc.Token
}

// LocalServerTokenPath is the file LocalServerToken reads, for messages.
func LocalServerTokenPath() string {
	return serverConfigFile
}

// --- Client config ---

// ProfileEntry is a named connection profile in the client config.
type ProfileEntry struct {
	Server string // server URL
	Token  string // API token
	Import string // path to a separate client config file to import
}

// ClientConfig holds connection settings for the CLI client.
// The default profile is at the top level (server + token).
// Named profiles are top-level TOML tables in the config file.
// Profiles is populated by LoadClient; it is not a direct TOML struct.
type ClientConfig struct {
	Server   string
	Token    string
	Profiles map[string]ProfileEntry
}

// ServerLocal is the sentinel value stored in the client config to indicate
// that this machine is the Poof! server. Internally it resolves to localhost.
const ServerLocal = "local"

// IsLocal reports whether this config is running in server mode (server = "local").
func (c *ClientConfig) IsLocal() bool {
	return c.Server == ServerLocal
}

// LoadClient reads the client config file, resolves the active profile, and
// applies env var overrides.
//
//   - profile:    named profile to use; "" means use the default (root-level fields)
//   - profileEnv: if true, read profile name from $POOF_PROFILE (errors if unset)
func LoadClient(profile string, profileEnv bool) (*ClientConfig, error) {
	if profileEnv {
		p := os.Getenv("POOF_PROFILE")
		if p == "" {
			return nil, fmt.Errorf("--profile-env specified but $POOF_PROFILE is not set")
		}
		profile = p
	}

	path := ClientConfigPath()
	var file ClientConfig
	if _, err := os.Stat(path); err == nil {
		var err error
		file, err = parseClientFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading config %s: %w", path, err)
		}
	}

	cfg, err := resolveProfile(file, profile)
	if err != nil {
		return nil, err
	}

	// Env var overrides (applied after profile resolution)
	if v := os.Getenv("POOF_SERVER"); v != "" {
		cfg.Server = v
	}
	if v := os.Getenv("POOF_TOKEN"); v != "" {
		cfg.Token = v
	}
	// No server configured on a machine that has a server config file: this
	// machine is the server. Only for the default profile; a named profile
	// names its own server.
	if cfg.Server == "" && profile == "" {
		if _, err := os.Stat(serverConfigFile); err == nil {
			cfg.Server = ServerLocal
		}
	}
	return cfg, nil
}

// parseClientFile decodes a client config TOML file.
// Named profiles are top-level TOML tables (not nested under [profiles.*]).
func parseClientFile(path string) (ClientConfig, error) {
	var raw map[string]interface{}
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return ClientConfig{}, err
	}
	cfg := ClientConfig{Profiles: make(map[string]ProfileEntry)}
	if v, ok := raw["server"].(string); ok {
		cfg.Server = v
	}
	if v, ok := raw["token"].(string); ok {
		cfg.Token = v
	}
	for k, v := range raw {
		if k == "server" || k == "token" {
			continue
		}
		table, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		entry := ProfileEntry{}
		if s, ok := table["server"].(string); ok {
			entry.Server = s
		}
		if t, ok := table["token"].(string); ok {
			entry.Token = t
		}
		if i, ok := table["import"].(string); ok {
			entry.Import = i
		}
		cfg.Profiles[k] = entry
	}
	return cfg, nil
}

func resolveProfile(file ClientConfig, profile string) (*ClientConfig, error) {
	if profile == "" {
		return &ClientConfig{Server: file.Server, Token: file.Token}, nil
	}
	entry, ok := file.Profiles[profile]
	if !ok {
		return nil, fmt.Errorf("profile %q not found in config", profile)
	}
	if entry.Import != "" {
		importPath := expandTilde(entry.Import)
		imported, err := parseClientFile(importPath)
		if err != nil {
			return nil, fmt.Errorf("importing profile %q from %s: %w", profile, importPath, err)
		}
		return &ClientConfig{Server: imported.Server, Token: imported.Token}, nil
	}
	return &ClientConfig{Server: entry.Server, Token: entry.Token}, nil
}

// ClientConfigPath returns the expected client config path regardless of whether
// the file exists. Used both for loading and for reporting to the user.
// When running under sudo, uses the invoking user's config dir instead of root's.
func ClientConfigPath() string {
	if v := os.Getenv("POOF_CONFIG"); v != "" {
		return v
	}
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		if u, err := user.Lookup(sudoUser); err == nil {
			return filepath.Join(u.HomeDir, ".config", "poof", "poof.toml")
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "poof", "poof.toml")
}

func expandTilde(p string) string {
	if len(p) >= 2 && p[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// DeleteClientSetting removes one key from the client config file, from the
// root or from a profile's table. A missing file or key is not an error.
func DeleteClientSetting(path, profile, key string) error {
	raw := make(map[string]interface{})
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return fmt.Errorf("reading config: %w", err)
	}
	if profile == "" {
		if _, ok := raw[key]; !ok {
			return nil
		}
		delete(raw, key)
	} else {
		table, _ := raw[profile].(map[string]interface{})
		if _, ok := table[key]; !ok {
			return nil
		}
		delete(table, key)
		raw[profile] = table
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	defer func() { _ = f.Close() }()
	return toml.NewEncoder(f).Encode(raw)
}

// ClientFileHasToken reports whether the client config file itself (not the
// environment) carries a token for the profile, in the clear.
func ClientFileHasToken(path, profile string) bool {
	file, err := parseClientFile(path)
	if err != nil {
		return false
	}
	if profile == "" {
		return file.Token != ""
	}
	entry, ok := file.Profiles[profile]
	if !ok {
		return false
	}
	if entry.Import != "" {
		imported, err := parseClientFile(expandTilde(entry.Import))
		return err == nil && imported.Token != ""
	}
	return entry.Token != ""
}

// WriteClientSetting writes or updates a single key in the client config file
// at path. The file is created if it doesn't exist and existing keys are
// preserved.
//
// profile selects where the key lands: "" writes the root-level field, a name
// writes into that profile's TOML table (creating it if needed). Writing the
// root field while a profile is active would silently corrupt the default
// server's config, which is what this parameter exists to prevent.
//
// A profile that delegates to another file via `import` is refused: the value
// would be written somewhere the loader never reads.
func WriteClientSetting(path, profile, key, value string) error {
	raw := make(map[string]interface{})
	if _, err := os.Stat(path); err == nil {
		if _, err := toml.DecodeFile(path, &raw); err != nil {
			return fmt.Errorf("reading config: %w", err)
		}
	}

	if profile == "" {
		raw[key] = value
	} else {
		table, _ := raw[profile].(map[string]interface{})
		if table == nil {
			table = make(map[string]interface{})
		}
		if imp, ok := table["import"].(string); ok && imp != "" {
			return fmt.Errorf("profile %q imports its settings from %s — edit that file instead", profile, imp)
		}
		table[key] = value
		raw[profile] = table
	}

	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	defer func() { _ = f.Close() }()
	return toml.NewEncoder(f).Encode(raw)
}
