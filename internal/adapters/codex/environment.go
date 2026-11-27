package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const classifierConfig = `cli_auth_credentials_store = "file"
project_root_markers = []
project_doc_max_bytes = 0

[features]
plugins = false
apps = false
hooks = false
skip_host_skill_discovery = true
omit_skill_descriptions = true
skill_search = false
`

// EnsureEnvironment prepares the persistent Codex home and workspace under dataDir.
func EnsureEnvironment(dataDir string) (string, error) {
	envDir, err := filepath.Abs(filepath.Join(dataDir, "codex"))
	if err != nil {
		return "", fmt.Errorf("resolve codex environment under %q: %w", dataDir, err)
	}
	homeDir := filepath.Join(envDir, "home")
	for _, dir := range []string{envDir, homeDir, filepath.Join(envDir, "workspace")} {
		if err := ensureDirectory(dir); err != nil {
			return "", err
		}
	}
	if err := ensureConfig(filepath.Join(homeDir, "config.toml")); err != nil {
		return "", err
	}
	if err := ensureAuthLink(filepath.Join(homeDir, "auth.json")); err != nil {
		return "", err
	}
	return envDir, nil
}

func ensureDirectory(path string) error {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a directory at %q", path)
	}
	return nil
}

func ensureConfig(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		err = publishConfig(path)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("publish codex config %q: %w", path, err)
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular codex config file at %q", path)
	}
	if info.Size() == int64(len(classifierConfig)) {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(data) == classifierConfig {
			return nil
		}
	}
	return fmt.Errorf("unexpected codex config contents at %q", path)
}

func publishConfig(path string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	_, writeErr := file.WriteString(classifierConfig)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	// A hard link publishes the complete file without replacing a concurrent creation.
	return os.Link(file.Name(), path)
}

func ensureAuthLink(path string) error {
	userCodexHome := os.Getenv("CODEX_HOME")
	if userCodexHome == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve auth target for %q: %w", path, err)
		}
		userCodexHome = filepath.Join(userHome, ".codex")
	}
	target, err := filepath.Abs(filepath.Join(userCodexHome, "auth.json"))
	if err != nil {
		return fmt.Errorf("resolve auth target for %q: %w", path, err)
	}
	if target == path {
		return fmt.Errorf("auth link %q would point to itself", path)
	}
	current, err := os.Readlink(path)
	if errors.Is(err, os.ErrNotExist) {
		err = os.Symlink(target, path)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		current, err = os.Readlink(path)
	}
	if err != nil {
		return err
	}
	if current != target {
		return fmt.Errorf("unexpected auth link target at %q: got %q, want %q", path, current, target)
	}
	return nil
}
