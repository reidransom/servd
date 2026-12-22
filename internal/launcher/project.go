package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/reidransom/servd/internal/config"
)

const (
	projectConfigName       = ".servd.toml"
	sharedProjectConfigName = "project.toml"
)

// HasProjectConfig checks for a repository marker without validating cmd.
// Commands such as down and logs must still work with a broken launch command.
func HasProjectConfig(dir string) (bool, error) {
	source, _, err := projectConfig(dir)
	return source != "", err
}

// projectConfig discovers the source and retains the shared table if present.
// A standalone file only has to exist for current-directory selection.
func projectConfig(dir string) (string, map[string]any, error) {
	standalone := false
	if _, err := os.Stat(filepath.Join(dir, projectConfigName)); err == nil {
		standalone = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}

	path := filepath.Join(dir, sharedProjectConfigName)
	project, err := readCommandFile(path)
	if err != nil {
		if standalone {
			// A standalone .servd.toml works even if an unrelated project.toml is invalid.
			return projectConfigName, nil, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, nil
		}
		return "", nil, err
	}
	section, configured := project["servd"]
	if standalone {
		if configured {
			return "", nil, fmt.Errorf("both .servd.toml and project.toml [servd] exist in %s; keep only one", dir)
		}
		return projectConfigName, nil, nil
	}
	if !configured {
		return "", nil, nil
	}
	values, ok := section.(map[string]any)
	if !ok {
		return "", nil, fmt.Errorf("invalid repository command file %s: [servd] must be a table", path)
	}
	return sharedProjectConfigName, values, nil
}

func readCommandFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read repository command file %s: %w", path, err)
	}

	var values map[string]any
	if err := toml.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("invalid repository command file %s: %w", path, err)
	}
	return values, nil
}

// readProjectCmd reads only the registered root's repository command.
func readProjectCmd(dir string) (cmd, source string, found bool, err error) {
	source, values, err := projectConfig(dir)
	if err != nil || source == "" {
		return "", "", false, err
	}
	path := filepath.Join(dir, source)
	if source == projectConfigName {
		values, err = readCommandFile(path)
		if err != nil {
			return "", "", false, err
		}
	} else {
		path += " [servd]"
	}
	value, ok := values["cmd"]
	if !ok {
		return "", "", false, fmt.Errorf("repository command file %s has no cmd", path)
	}
	cmd, ok = value.(string)
	if !ok {
		return "", "", false, fmt.Errorf("repository command file %s has a non-string cmd", path)
	}
	if strings.TrimSpace(cmd) == "" {
		return "", "", false, fmt.Errorf("repository command file %s has a blank cmd", path)
	}
	return cmd, source, true, nil
}

func missingCommandError(site config.Site) error {
	return fmt.Errorf("no command configured for %s\ncreate %s with a nonblank cmd, set cmd under [servd] in project.toml, or run:\n  servd rm %s\n  servd add %s -- <command>", site.Path, filepath.Join(site.Path, projectConfigName), site.Slug, site.Path)
}
