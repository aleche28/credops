// Package config finds, reads and validates credops' structural configuration file,
// config.yaml (ADR-0005). The operator edits the file by hand; credops never writes it. The
// file references credentials and never contains them: this package resolves the references
// but never reads a credential value.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// EnvVar names the environment variable that points at the configuration file.
const EnvVar = "CREDOPS_CONFIG"

// version is the file schema version this build reads. When a second one exists, this becomes
// a list and the messages that name it list them all.
const version = 1

// ErrNotFound reports that there is no file at the default location, or no default location
// at all (the OS user config directory is unknown). A command that needs
// nothing from the file can ignore it; a file named by --config or CREDOPS_CONFIG that does
// not exist is a different error, never ErrNotFound.
var ErrNotFound = errors.New("no configuration file")

// Env is what locating and loading the file needs from the environment. Tests replace it;
// OSEnv returns the real one.
type Env struct {
	Getenv        func(key string) string
	UserConfigDir func() (string, error)
	UserHomeDir   func() (string, error)
}

// OSEnv returns the process environment.
func OSEnv() Env {
	return Env{Getenv: os.Getenv, UserConfigDir: os.UserConfigDir, UserHomeDir: os.UserHomeDir}
}

// location is a resolved path to the file, and what named it: "--config", EnvVar, or "" for
// the default location. A file the operator named must exist.
type location struct {
	path    string
	namedBy string
}

// locate picks the file: flag (the --config value, "" when not given) wins, then
// CREDOPS_CONFIG, then config.yaml in a credops directory under the OS user config directory.
// The working directory is never searched. An empty CREDOPS_CONFIG counts as unset.
func locate(flag string, env Env) (location, error) {
	if flag != "" {
		return location{path: flag, namedBy: "--config"}, nil
	}
	if p := env.Getenv(EnvVar); p != "" {
		return location{path: p, namedBy: EnvVar}, nil
	}
	dir, err := env.UserConfigDir()
	if err != nil {
		// No default location means no default file: a command that doesn't need one carries on.
		return location{}, fmt.Errorf("%w: no default location (%w); name one with --config or %s",
			ErrNotFound, err, EnvVar)
	}
	return location{path: filepath.Join(dir, "credops", "config.yaml")}, nil
}

// Read finds the configuration file, then reads, decodes and validates it, and resolves the
// paths it references. flag is the --config value, "" when the flag wasn't given; the CLI
// refuses an explicitly empty one. A missing file at the default location returns an error
// wrapping ErrNotFound that names the path looked at.
func Read(flag string, env Env) (*Config, error) {
	loc, err := locate(flag, env)
	if err != nil {
		return nil, err
	}
	return load(loc, env)
}

func load(loc location, env Env) (*Config, error) {
	data, err := os.ReadFile(loc.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if loc.namedBy != "" {
				return nil, fmt.Errorf("configuration file %s, named by %s, does not exist", loc.path, loc.namedBy)
			}
			return nil, fmt.Errorf("%w at %s: create it, or name one with --config or %s",
				ErrNotFound, loc.path, EnvVar)
		}
		return nil, fmt.Errorf("reading configuration: %w", err)
	}
	abs, err := filepath.Abs(loc.path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", loc.path, err)
	}
	cfg, err := parse(data, filepath.Dir(abs), env.UserHomeDir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", loc.path, err)
	}
	return cfg, nil
}

// Config is a validated configuration file.
type Config struct {
	Version int
	// Tenants, sorted by alias.
	Tenants []Tenant
}

// Tenant is one entry under tenants: the app registration the read-only sync authenticates as.
type Tenant struct {
	// Alias names the tenant on the command line. The store identifies it by TenantID.
	Alias string
	// TenantID and ClientID are GUIDs, lowercased.
	TenantID string
	ClientID string
	Auth     Auth
}

// Auth is how a tenant authenticates: CertificateAuth or SecretAuth.
type Auth interface{ isAuth() }

// CertificateAuth is auth: certificate.
type CertificateAuth struct {
	// CertificateFile is an absolute path.
	CertificateFile string
	// Password is nil when the certificate has none.
	Password *Ref
}

// SecretAuth is auth: secret.
type SecretAuth struct {
	Secret Ref
}

func (CertificateAuth) isAuth() {}
func (SecretAuth) isAuth()      {}

// Ref references a credential value; exactly one field is set. File is an absolute path; Env
// names an environment variable. Neither is read here.
type Ref struct {
	File string
	Env  string
}

// rawFile is the file's shape, decoded strictly: every key a struct field, nothing into any.
type rawFile struct {
	Version int                  `yaml:"version"`
	Tenants map[string]rawTenant `yaml:"tenants"`
}

type rawTenant struct {
	TenantID string `yaml:"tenant_id"`
	ClientID string `yaml:"client_id"`
	Auth     string `yaml:"auth"`
	// The credential keys of every auth kind. Pointers, so that a key given with an empty value
	// is told apart from an absent one. A new key also goes in credentialKeys, and in authKinds
	// under the kinds that take it.
	CertificateFile         *string `yaml:"certificate_file"`
	CertificatePasswordFile *string `yaml:"certificate_password_file"`
	CertificatePasswordEnv  *string `yaml:"certificate_password_env"`
	ClientSecretFile        *string `yaml:"client_secret_file"`
	ClientSecretEnv         *string `yaml:"client_secret_env"`
}

// credentialKeys lists the tenant's credential keys, in the order errors check them.
func (raw rawTenant) credentialKeys() []credentialKey {
	return []credentialKey{
		{"certificate_file", raw.CertificateFile},
		{"certificate_password_file", raw.CertificatePasswordFile},
		{"certificate_password_env", raw.CertificatePasswordEnv},
		{"client_secret_file", raw.ClientSecretFile},
		{"client_secret_env", raw.ClientSecretEnv},
	}
}

type credentialKey struct {
	name  string
	value *string
}

// authKinds maps each auth kind to the credential keys it takes; any other credential key is
// refused, so a key that belongs to another kind can't be silently ignored.
var authKinds = map[string][]string{
	"certificate": {"certificate_file", "certificate_password_file", "certificate_password_env"},
	"secret":      {"client_secret_file", "client_secret_env"},
}

const supportedAuth = "certificate, secret"

var (
	aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	guidRE  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// parse decodes data and validates it. baseDir is the absolute directory holding the file;
// home is called only if a path starts with ~.
func parse(data []byte, baseDir string, home func() (string, error)) (*Config, error) {
	// The version comes first and loosely, so that a file of a version this build doesn't know
	// is refused for its version, not for a key that version added.
	var head struct {
		Version *int `yaml:"version"`
	}
	if err := yaml.Load(data, &head, yaml.WithUniqueKeys()); err != nil {
		return nil, err
	}
	if head.Version == nil {
		return nil, fmt.Errorf("version is required; supported: %d", version)
	}
	if *head.Version != version {
		return nil, fmt.Errorf("unsupported version %d; supported: %d", *head.Version, version)
	}

	var raw rawFile
	if err := yaml.Load(data, &raw, yaml.WithKnownFields(), yaml.WithUniqueKeys()); err != nil {
		return nil, err
	}

	r := resolver{baseDir: baseDir, home: home}
	cfg := &Config{Version: raw.Version}
	var errs []error
	byID := map[string]string{} // tenant ID -> alias
	for _, alias := range slices.Sorted(maps.Keys(raw.Tenants)) {
		t, err := r.tenant(alias, raw.Tenants[alias])
		if err != nil {
			errs = append(errs, fmt.Errorf("tenant %q: %w", alias, err))
			continue
		}
		if other, ok := byID[t.TenantID]; ok {
			errs = append(errs, fmt.Errorf("tenants %q and %q have the same tenant_id %s", other, alias, t.TenantID))
			continue
		}
		byID[t.TenantID] = alias
		cfg.Tenants = append(cfg.Tenants, t)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cfg, nil
}

type resolver struct {
	baseDir string
	home    func() (string, error)
}

func (r resolver) tenant(alias string, raw rawTenant) (Tenant, error) {
	if !aliasRE.MatchString(alias) {
		return Tenant{}, errors.New("alias must be lowercase letters, digits, '-' and '_', starting with a letter or digit")
	}
	tenantID, err := guid("tenant_id", raw.TenantID)
	if err != nil {
		return Tenant{}, err
	}
	clientID, err := guid("client_id", raw.ClientID)
	if err != nil {
		return Tenant{}, err
	}
	auth, err := r.auth(raw)
	if err != nil {
		return Tenant{}, err
	}
	return Tenant{Alias: alias, TenantID: tenantID, ClientID: clientID, Auth: auth}, nil
}

func guid(key, v string) (string, error) {
	if v == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	if !guidRE.MatchString(v) {
		return "", fmt.Errorf("%s %q is not a GUID", key, v)
	}
	return strings.ToLower(v), nil
}

func (r resolver) auth(raw rawTenant) (Auth, error) {
	takes, ok := authKinds[raw.Auth]
	switch {
	case raw.Auth == "":
		return nil, errors.New("auth is required; supported: " + supportedAuth)
	case !ok:
		return nil, fmt.Errorf("unknown auth %q; supported: %s", raw.Auth, supportedAuth)
	}
	for _, k := range raw.credentialKeys() {
		if k.value != nil && !slices.Contains(takes, k.name) {
			return nil, fmt.Errorf("auth %s does not take %s", raw.Auth, k.name)
		}
	}

	if raw.Auth == "secret" {
		return r.secret(raw)
	}
	return r.certificate(raw)
}

func (r resolver) secret(raw rawTenant) (Auth, error) {
	ref, err := r.ref("client_secret_file", raw.ClientSecretFile,
		"client_secret_env", raw.ClientSecretEnv, "exactly one")
	if err != nil {
		return nil, err
	}
	return SecretAuth{Secret: ref}, nil
}

func (r resolver) certificate(raw rawTenant) (Auth, error) {
	if raw.CertificateFile == nil {
		return nil, errors.New("auth certificate requires certificate_file")
	}
	file, err := r.path("certificate_file", *raw.CertificateFile)
	if err != nil {
		return nil, err
	}
	a := CertificateAuth{CertificateFile: file}
	if raw.CertificatePasswordFile != nil || raw.CertificatePasswordEnv != nil {
		ref, err := r.ref("certificate_password_file", raw.CertificatePasswordFile,
			"certificate_password_env", raw.CertificatePasswordEnv, "at most one")
		if err != nil {
			return nil, err
		}
		a.Password = &ref
	}
	return a, nil
}

// ref builds a Ref from a file key and an env key, exactly one of which must be set; rule is
// how the error message words that.
func (r resolver) ref(fileKey string, file *string, envKey string, env *string, rule string) (Ref, error) {
	if (file == nil) == (env == nil) {
		return Ref{}, fmt.Errorf("takes %s of %s, %s", rule, fileKey, envKey)
	}
	if env != nil {
		if *env == "" {
			return Ref{}, fmt.Errorf("%s is empty", envKey)
		}
		return Ref{Env: *env}, nil
	}
	p, err := r.path(fileKey, *file)
	if err != nil {
		return Ref{}, err
	}
	return Ref{File: p}, nil
}

// path makes a path from the file absolute: a leading ~ or ~/ is the user's home directory,
// and any other relative path is relative to the directory holding the file.
func (r resolver) path(key, p string) (string, error) {
	switch {
	case p == "":
		return "", fmt.Errorf("%s is empty", key)
	case p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+string(filepath.Separator)):
		home, err := r.home()
		if err != nil {
			return "", fmt.Errorf("%s: expanding ~: %w", key, err)
		}
		return filepath.Join(home, p[1:]), nil
	case strings.HasPrefix(p, "~"):
		return "", fmt.Errorf("%s %q: ~user is not supported; use ~/ or a full path", key, p)
	case filepath.IsAbs(p):
		return filepath.Clean(p), nil
	default:
		return filepath.Join(r.baseDir, p), nil
	}
}
