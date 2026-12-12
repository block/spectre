package skills_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/skills"
)

func TestInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills")
	installedBefore := map[string]string{
		"spectre-plan/SKILL.md": "old plan",
		"spectre-plan/stale.md": "dropped from the new version",
		"unrelated/SKILL.md":    "another tool's skill",
	}
	for name, content := range installedBefore {
		assert.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750))
		assert.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	bundle := skills.NewBundle(fstest.MapFS{
		"README.md":                         {Data: []byte("not a skill")},
		"spectre-plan/SKILL.md":             {Data: []byte("new plan")},
		"spectre-migrate/SKILL.md":          {Data: []byte("migrate")},
		"spectre-migrate/reference/note.md": {Data: []byte("note")},
	})
	installed, err := bundle.Install(skills.Config{Dir: dir})
	assert.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "spectre-migrate"), filepath.Join(dir, "spectre-plan")}, installed)
	assert.Equal(t, map[string]string{
		"spectre-migrate/SKILL.md":          "migrate",
		"spectre-migrate/reference/note.md": "note",
		"spectre-plan/SKILL.md":             "new plan",
		"unrelated/SKILL.md":                "another tool's skill",
	}, readTree(t, dir))
}

// readTree returns the content of every file under dir, by slash-separated path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		files[path] = string(data)
		return err
	})
	assert.NoError(t, err)
	return files
}
