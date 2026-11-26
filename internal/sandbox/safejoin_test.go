package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSafeJoin(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "src"), filepath.Join(root, "inside")); err != nil {
		t.Fatal(err)
	}

	ok := []string{"src/pkg/x.py", "new/file.txt", "src/../src/a.py", "inside/pkg/y.py", "."}
	for _, rel := range ok {
		got, err := SafeJoin(root, rel)
		if err != nil {
			t.Errorf("SafeJoin(%q) unexpected error: %v", rel, err)
			continue
		}
		realRoot, _ := filepath.EvalSymlinks(root)
		if !within(realRoot, got) {
			t.Errorf("SafeJoin(%q) = %q, outside root", rel, got)
		}
	}

	bad := []string{"", "/etc/passwd", "../x", "src/../../x", "escape/secret", "escape", "a\x00b"}
	for _, rel := range bad {
		if _, err := SafeJoin(root, rel); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("SafeJoin(%q) err = %v, want ErrUnsafePath", rel, err)
		}
	}
}
