package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Spiritreader/avior-go/globalstate"
)

func TestSaveCreatesWorldWritableConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose Unix file mode bits")
	}
	_ = Instance()
	path := filepath.Join(globalstate.ReflectionPath(), "config.json")
	previous, readErr := os.ReadFile(path)
	hadPrevious := readErr == nil
	t.Cleanup(func() {
		if hadPrevious {
			_ = os.WriteFile(path, previous, 0o666)
		} else {
			_ = os.Remove(path)
		}
	})

	if err := Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat saved config: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o666 {
		t.Fatalf("saved config mode = %04o, want 0666", got)
	}
}
