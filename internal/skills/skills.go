// Package skills installs the agent skills that guide an LLM through a SPECTRE
// migration into the directory an agent reads skills from.
package skills

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/alecthomas/errors"
)

// Config selects where skills are installed.
type Config struct {
	// Dir holds one directory per skill.
	Dir string `default:"~/.agents/skills" type:"path" placeholder:"DIR" help:"Directory the agent reads skills from, one directory per skill."`
}

// Bundle holds skills, one directory each at its root. Files at its root, such
// as a README, are not skills.
type Bundle struct {
	files fs.FS
}

// NewBundle reads skills from files.
func NewBundle(files fs.FS) Bundle {
	return Bundle{files: files}
}

// Install writes each skill into config.Dir and returns their directories. It
// replaces an installed skill of the same name, so dropped files do not linger.
func (b Bundle) Install(config Config) (installed []string, err error) {
	entries, err := fs.ReadDir(b.files, ".")
	if err != nil {
		return nil, errors.Wrap(err, "read bundled skills")
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skill, err := fs.Sub(b.files, entry.Name())
		if err != nil {
			return nil, errors.Wrapf(err, "read skill %s", entry.Name())
		}
		target := filepath.Join(config.Dir, entry.Name())
		if err := os.RemoveAll(target); err != nil {
			return nil, errors.Wrapf(err, "remove installed skill %s", entry.Name())
		}
		if err := os.CopyFS(target, skill); err != nil {
			return nil, errors.Wrapf(err, "install skill %s", entry.Name())
		}
		installed = append(installed, target)
	}
	return installed, nil
}
