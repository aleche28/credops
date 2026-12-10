package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	tid1 = "0f3c1d2e-aaaa-4bbb-8ccc-111111111111"
	tid2 = "77b2e3f4-aaaa-4bbb-8ccc-222222222222"
	cid  = "8a1d0000-aaaa-4bbb-8ccc-333333333333"
)

// fakeEnv is an Env with no process state: vars, a config dir and a home directory.
func fakeEnv(vars map[string]string, configDir, home string) Env {
	return Env{
		Getenv:        func(k string) string { return vars[k] },
		UserConfigDir: func() (string, error) { return configDir, nil },
		UserHomeDir:   func() (string, error) { return home, nil },
	}
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// loadContent writes content to a config file in a temp dir and loads it, with home as the home dir.
func loadContent(t *testing.T, content string) (*Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "config.yaml"), content)
	cfg, err := load(location{path, "--config"}, fakeEnv(nil, "", "/home/op"))
	return cfg, dir, err
}

func wantErr(t *testing.T, err error, substrs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want one containing %q", substrs)
	}
	for _, s := range substrs {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("err = %q, want it to contain %q", err, s)
		}
	}
}

func TestLocatePrecedence(t *testing.T) {
	def := location{path: filepath.Join("/cfg", "credops", "config.yaml")}
	tests := []struct {
		name string
		flag string
		vars map[string]string
		want location
	}{
		{"flag wins over variable", "/a.yaml", map[string]string{EnvVar: "/b.yaml"}, location{"/a.yaml", "--config"}},
		{"variable wins over default", "", map[string]string{EnvVar: "/b.yaml"}, location{"/b.yaml", EnvVar}},
		{"empty variable is unset", "", map[string]string{EnvVar: ""}, def},
		{"default", "", nil, def},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := locate(tt.flag, fakeEnv(tt.vars, "/cfg", "/home/op"))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("locate = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLocateUserConfigDirFails(t *testing.T) {
	env := fakeEnv(nil, "", "")
	env.UserConfigDir = func() (string, error) { return "", errors.New("no $HOME") }
	_, err := Read("", env)
	wantErr(t, err, "no $HOME", "--config", EnvVar)
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound: with no default location there is no default file", err)
	}
}

func TestReadMissingFiles(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.yaml")

	for _, tt := range []struct {
		name, flag string
		vars       map[string]string
		namedBy    string
	}{
		{"named by flag", missing, nil, "--config"},
		{"named by variable", "", map[string]string{EnvVar: missing}, EnvVar},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Read(tt.flag, fakeEnv(tt.vars, dir, ""))
			wantErr(t, err, missing, tt.namedBy, "does not exist")
			if errors.Is(err, ErrNotFound) {
				t.Error("a named missing file must not be ErrNotFound")
			}
		})
	}
	t.Run("default", func(t *testing.T) {
		_, err := Read("", fakeEnv(nil, dir, ""))
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
		wantErr(t, err, filepath.Join(dir, "credops", "config.yaml"))
	})
}

func TestReadFromEachLocation(t *testing.T) {
	dir := t.TempDir()
	content := "version: 1\n"
	flagFile := write(t, filepath.Join(dir, "flag.yaml"), content)
	envFile := write(t, filepath.Join(dir, "env.yaml"), content)
	write(t, filepath.Join(dir, "credops", "config.yaml"), content)

	for _, tt := range []struct {
		name, flag string
		vars       map[string]string
	}{
		{"flag", flagFile, map[string]string{EnvVar: "/missing"}},
		{"variable", "", map[string]string{EnvVar: envFile}},
		{"default", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Read(tt.flag, fakeEnv(tt.vars, dir, ""))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Version != 1 || len(cfg.Tenants) != 0 {
				t.Errorf("cfg = %+v, want version 1 and no tenants", cfg)
			}
		})
	}
}

func TestStrictDecoding(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{"unknown top-level key", "version: 1\nchannels: {}\n", []string{"line 2", "channels"}},
		{"unknown tenant key", "version: 1\ntenants:\n  a:\n    tenant_id: " + tid1 + "\n    tenantid: x\n", []string{"line 5", "tenantid"}},
		{"duplicate key", "version: 1\nversion: 1\n", []string{"line 2", `"version" already defined at line 1`}},
		{"duplicate alias", "version: 1\ntenants:\n  a: {}\n  a: {}\n", []string{"line 4", `"a" already defined at line 3`}},
		{"missing version", "tenants: {}\n", []string{"version is required", "supported: 1"}},
		{"unknown version", "version: 2\nsomething_new: true\n", []string{"unsupported version 2", "supported: 1"}},
		{"empty file", "", []string{"no documents"}},
		{"two documents", "version: 1\n---\nversion: 1\n", []string{"single document"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := loadContent(t, tt.content)
			wantErr(t, err, tt.want...)
		})
	}
}

// tenant renders a config with one tenant "a" whose entry has the given extra lines.
func tenant(lines ...string) string {
	s := "version: 1\ntenants:\n  a:\n    tenant_id: " + tid1 + "\n    client_id: " + cid + "\n"
	for _, l := range lines {
		s += "    " + l + "\n"
	}
	return s
}

func TestValidAuth(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  func(dir string) Auth
	}{
		{
			"certificate",
			[]string{"auth: certificate", "certificate_file: certs/a.pem"},
			func(dir string) Auth { return CertificateAuth{CertificateFile: filepath.Join(dir, "certs", "a.pem")} },
		},
		{
			"certificate with password file",
			[]string{"auth: certificate", "certificate_file: /etc/a.pfx", "certificate_password_file: pw"},
			func(dir string) Auth {
				return CertificateAuth{CertificateFile: "/etc/a.pfx", Password: &Ref{File: filepath.Join(dir, "pw")}}
			},
		},
		{
			"certificate with password variable",
			[]string{"auth: certificate", "certificate_file: /etc/a.pfx", "certificate_password_env: PW"},
			func(string) Auth { return CertificateAuth{CertificateFile: "/etc/a.pfx", Password: &Ref{Env: "PW"}} },
		},
		{
			"secret file",
			[]string{"auth: secret", "client_secret_file: ~/secret"},
			func(string) Auth { return SecretAuth{Secret: Ref{File: "/home/op/secret"}} },
		},
		{
			"secret variable",
			[]string{"auth: secret", "client_secret_env: SECRET"},
			func(string) Auth { return SecretAuth{Secret: Ref{Env: "SECRET"}} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, dir, err := loadContent(t, tenant(tt.lines...))
			if err != nil {
				t.Fatal(err)
			}
			want := []Tenant{{Alias: "a", TenantID: tid1, ClientID: cid, Auth: tt.want(dir)}}
			if !reflect.DeepEqual(cfg.Tenants, want) {
				t.Errorf("Tenants = %+v, want %+v", cfg.Tenants, want)
			}
		})
	}
}

func TestInvalidAuth(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string
	}{
		{"no auth", []string{"certificate_file: a.pem"}, "auth is required"},
		{"unknown auth", []string{"auth: password"}, `unknown auth "password"`},
		{"certificate without file", []string{"auth: certificate"}, "requires certificate_file"},
		{"certificate with empty file", []string{"auth: certificate", `certificate_file: ""`}, "certificate_file is empty"},
		{
			"certificate with both passwords",
			[]string{"auth: certificate", "certificate_file: a.pem", "certificate_password_file: pw", "certificate_password_env: PW"},
			"at most one of certificate_password_file, certificate_password_env",
		},
		{
			"certificate with empty password variable",
			[]string{"auth: certificate", "certificate_file: a.pem", `certificate_password_env: ""`},
			"certificate_password_env is empty",
		},
		{
			"certificate with secret file",
			[]string{"auth: certificate", "certificate_file: a.pem", "client_secret_file: s"},
			"auth certificate does not take client_secret_file",
		},
		{
			"certificate with secret variable",
			[]string{"auth: certificate", "certificate_file: a.pem", "client_secret_env: S"},
			"auth certificate does not take client_secret_env",
		},
		{"secret with neither", []string{"auth: secret"}, "exactly one of client_secret_file, client_secret_env"},
		{
			"secret with both",
			[]string{"auth: secret", "client_secret_file: s", "client_secret_env: S"},
			"exactly one of client_secret_file, client_secret_env",
		},
		{"secret with empty file", []string{"auth: secret", `client_secret_file: ""`}, "client_secret_file is empty"},
		{"secret with empty variable", []string{"auth: secret", `client_secret_env: ""`}, "client_secret_env is empty"},
		{
			"secret with certificate file",
			[]string{"auth: secret", "client_secret_env: S", "certificate_file: a.pem"},
			"auth secret does not take certificate_file",
		},
		{
			"secret with certificate password",
			[]string{"auth: secret", "client_secret_env: S", "certificate_password_env: PW"},
			"auth secret does not take certificate_password_env",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := loadContent(t, tenant(tt.lines...))
			wantErr(t, err, `tenant "a"`, tt.want)
		})
	}
}

func TestTenantIdentity(t *testing.T) {
	entry := func(alias, tenantID string) string {
		return "  " + alias + ":\n    tenant_id: " + tenantID + "\n    client_id: " + cid +
			"\n    auth: secret\n    client_secret_env: S\n"
	}
	tests := []struct {
		name    string
		tenants string
		want    []string
	}{
		{"duplicate tenant_id", entry("a", tid1) + entry("b", tid1), []string{`tenants "a" and "b" have the same tenant_id ` + tid1}},
		{
			"duplicate tenant_id in another case",
			entry("a", tid1) + entry("b", strings.ToUpper(tid1)),
			[]string{`tenants "a" and "b" have the same tenant_id ` + tid1},
		},
		{"missing tenant_id", "  a:\n    client_id: " + cid + "\n    auth: secret\n    client_secret_env: S\n", []string{"tenant_id is required"}},
		{"tenant_id not a GUID", entry("a", "contoso.onmicrosoft.com"), []string{`tenant_id "contoso.onmicrosoft.com" is not a GUID`}},
		{"bad alias", entry("Contoso", tid1), []string{`tenant "Contoso": alias must be lowercase`}},
		{"every error reported", entry("Bad", tid1) + entry("worse", "x"), []string{`tenant "Bad"`, `tenant "worse"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := loadContent(t, "version: 1\ntenants:\n"+tt.tenants)
			wantErr(t, err, tt.want...)
		})
	}
}

func TestTenantsSortedAndLowercased(t *testing.T) {
	content := "version: 1\ntenants:\n" +
		"  zeta:\n    tenant_id: " + strings.ToUpper(tid2) + "\n    client_id: " + strings.ToUpper(cid) +
		"\n    auth: secret\n    client_secret_env: S\n" +
		"  alpha:\n    tenant_id: " + tid1 + "\n    client_id: " + cid + "\n    auth: secret\n    client_secret_env: S\n"
	cfg, _, err := loadContent(t, content)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tenants) != 2 || cfg.Tenants[0].Alias != "alpha" || cfg.Tenants[1].Alias != "zeta" {
		t.Fatalf("Tenants = %+v, want alpha then zeta", cfg.Tenants)
	}
	if cfg.Tenants[1].TenantID != tid2 || cfg.Tenants[1].ClientID != cid {
		t.Errorf("zeta = %+v, want lowercased IDs", cfg.Tenants[1])
	}
}

func TestPaths(t *testing.T) {
	r := resolver{baseDir: "/etc/credops", home: func() (string, error) { return "/home/op", nil }}
	tests := []struct {
		in, want string
	}{
		{"~", "/home/op"},
		{"~/certs/a.pem", "/home/op/certs/a.pem"},
		{"certs/a.pem", "/etc/credops/certs/a.pem"},
		{"../shared/a.pem", "/etc/shared/a.pem"},
		{"/srv/a.pem", "/srv/a.pem"},
		{"/srv/../a.pem", "/a.pem"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := r.path("certificate_file", tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if got != filepath.FromSlash(tt.want) {
				t.Errorf("path(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}

	t.Run("~user", func(t *testing.T) {
		_, err := r.path("certificate_file", "~op/a.pem")
		wantErr(t, err, "~user is not supported")
	})
	t.Run("home unknown", func(t *testing.T) {
		r := resolver{baseDir: "/etc/credops", home: func() (string, error) { return "", errors.New("no $HOME") }}
		_, err := r.path("certificate_file", "~/a.pem")
		wantErr(t, err, "no $HOME")
		if _, err := r.path("certificate_file", "a.pem"); err != nil {
			t.Errorf("a path without ~ must not need the home directory: %v", err)
		}
	})
}

func TestRelativeToConfigFileNotWorkingDir(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "conf", "config.yaml"),
		tenant("auth: certificate", "certificate_file: certs/a.pem"))
	t.Chdir(dir)
	cfg, err := Read(filepath.Join("conf", "config.yaml"), fakeEnv(nil, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Tenants[0].Auth.(CertificateAuth).CertificateFile
	if want := filepath.Join(dir, "conf", "certs", "a.pem"); got != want {
		t.Errorf("CertificateFile = %q, want %q", got, want)
	}
}
