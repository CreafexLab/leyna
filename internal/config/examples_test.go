package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The shipped examples must stay valid under the strict parsers.
func TestDeployExamplesParse(t *testing.T) {
	dir := filepath.Join("..", "..", "deploy", "examples")
	if _, err := LoadRepo(filepath.Join(dir, "leyna.yaml")); err != nil {
		t.Fatalf("leyna.yaml: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Remaining example files contain Unix absolute paths (/usr/bin/gcloud, /run/leyna, /etc/leyna).
		return
	}
	copyPrivate := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := LoadOperatorFile(copyPrivate("operator-config.yaml")); err != nil {
		t.Fatalf("operator-config.yaml: %v", err)
	}
	if _, err := LoadDaemon(copyPrivate("daemon.yaml"), true); err != nil {
		t.Fatalf("daemon.yaml: %v", err)
	}
	if _, err := LoadBackupJob(copyPrivate("backup.yaml"), true); err != nil {
		t.Fatalf("backup.yaml: %v", err)
	}
}
