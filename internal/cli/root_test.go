package cli

import (
	"strings"
	"testing"
)

func TestConfigFlagReachesSubcommands(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
		err  string
	}{
		{"not given", []string{"version"}, "", ""},
		{"after the subcommand", []string{"version", "--config", "/a.yaml"}, "/a.yaml", ""},
		{"before the subcommand", []string{"--config=/a.yaml", "version"}, "/a.yaml", ""},
		{"empty", []string{"version", "--config="}, "", "empty path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := newRootCmd()
			root.SetArgs(tt.args)
			cmd, err := root.ExecuteC()
			if err != nil {
				t.Fatal(err)
			}
			got, err := configPath(cmd)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("configPath err = %v, want one containing %q", err, tt.err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("configPath = %q, %v; want %q, nil", got, err, tt.want)
			}
		})
	}
}

// Only a command that reads the file needs it to exist (ADR-0005).
func TestMissingConfigDoesNotBreakVersion(t *testing.T) {
	code, _, stderr := run(t, "version", "--config", "/does/not/exist.yaml")
	if code != 0 {
		t.Errorf("exit code = %d, want 0 (stderr %q)", code, stderr)
	}
}
