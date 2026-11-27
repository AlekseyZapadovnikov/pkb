package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"pkb/internal/usecase/service"
	"pkb/internal/usecase/service/config"
)

type Client struct {
	cfg    config.ProviderConfig
	envDir string
}

func NewClient(cfg config.ProviderConfig, envDir string) *Client {
	return &Client{cfg: cfg, envDir: envDir}
}

func (c *Client) GenerateJSON(ctx context.Context, req service.GenerateRequest) (json.RawMessage, error) {
	homeDir := filepath.Join(c.envDir, "home")
	authPath := filepath.Join(homeDir, "auth.json")
	if err := checkAuthFile(authPath); err != nil {
		return nil, fmt.Errorf("codex file login unavailable at %q: %w", authPath, err)
	}

	parentDir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("get PKB working directory: %w", err)
	}
	tempDir := resolvePath(parentDir, os.TempDir())
	outputFile, err := os.CreateTemp(tempDir, "pkb-codex-output-*.json")
	if err != nil {
		return nil, fmt.Errorf("create codex output file: %w", err)
	}
	outputPath := outputFile.Name()
	defer func() {
		_ = os.Remove(outputPath)
	}()
	if err := outputFile.Close(); err != nil {
		return nil, fmt.Errorf("close codex output file: %w", err)
	}

	args := []string{
		"--ask-for-approval", "never",
		"exec",
		"--json",
		"--ephemeral",
		"--skip-git-repo-check",
		"--sandbox", "read-only",
		"--color", "never",
		"-o", outputPath,
	}
	if c.cfg.Model != "" {
		args = append(args, "-m", c.cfg.Model)
	}
	args = append(args, "-")

	cmd := exec.CommandContext(ctx, "codex", args...)
	cmd.Dir = filepath.Join(c.envDir, "workspace")
	cmd.Env = classifierEnv(homeDir, parentDir)
	cmd.Stdin = strings.NewReader(buildPrompt(req))

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	usage, diagnostics := parseCLIOutput(stdout)
	if usage != nil {
		attrs := []any{
			"job_id", req.JobID,
			"input_tokens", *usage.InputTokens,
			"output_tokens", *usage.OutputTokens,
			"total_tokens", *usage.InputTokens + *usage.OutputTokens,
		}
		if usage.CachedInputTokens != nil {
			attrs = append(attrs, "cached_input_tokens", *usage.CachedInputTokens)
		}
		slog.Info("classification token usage", attrs...)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if message := strings.TrimSpace(stderr.String()); message != "" {
			diagnostics = append(diagnostics, message)
		}
		if len(diagnostics) != 0 {
			return nil, fmt.Errorf("run codex: %w: %s", err, strings.Join(diagnostics, "\n"))
		}
		return nil, fmt.Errorf("run codex: %w", err)
	}

	data, err := os.ReadFile(outputPath)
	if err != nil {
		return nil, fmt.Errorf("read codex output: %w", err)
	}
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 {
		return nil, errors.New("codex response has empty content")
	}

	var raw json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode codex response as json: %w", err)
	}

	return raw, nil
}

type tokenUsage struct {
	InputTokens       *int64 `json:"input_tokens"`
	OutputTokens      *int64 `json:"output_tokens"`
	CachedInputTokens *int64 `json:"cached_input_tokens"`
}

func parseCLIOutput(stdout []byte) (*tokenUsage, []string) {
	var usage *tokenUsage
	var diagnostics []string
	for line := range bytes.Lines(stdout) {
		var event struct {
			Type    string      `json:"type"`
			Usage   *tokenUsage `json:"usage"`
			Message string      `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
			Item struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"item"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		switch event.Type {
		case "turn.completed":
			if event.Usage != nil && event.Usage.InputTokens != nil && event.Usage.OutputTokens != nil {
				usage = event.Usage
			}
		case "error":
			if event.Message != "" {
				diagnostics = append(diagnostics, event.Message)
			}
		case "turn.failed":
			if event.Error.Message != "" {
				diagnostics = append(diagnostics, event.Error.Message)
			}
		case "item.completed":
			if event.Item.Type == "error" && event.Item.Message != "" {
				diagnostics = append(diagnostics, event.Item.Message)
			}
		}
	}
	return usage, diagnostics
}

func checkAuthFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular auth file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}

func classifierEnv(homeDir, parentDir string) []string {
	// Codex also discovers skills under the OS home, independently of CODEX_HOME.
	env := []string{"CODEX_HOME=" + homeDir, "HOME=" + homeDir, "USERPROFILE=" + homeDir}
	// Inherit only system settings needed by the CLI and its network client.
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "PATH", "USER", "LOGNAME", "SYSTEMROOT",
			"LANG", "LANGUAGE", "TZ", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			env = append(env, entry)
		case "TMPDIR", "TMP", "TEMP", "CODEX_CA_CERTIFICATE", "SSL_CERT_FILE":
			env = append(env, key+"="+resolvePath(parentDir, value))
		case "SSL_CERT_DIR":
			dirs := filepath.SplitList(value)
			for i, dir := range dirs {
				dirs[i] = resolvePath(parentDir, dir)
			}
			env = append(env, key+"="+strings.Join(dirs, string(os.PathListSeparator)))
		default:
			if strings.HasPrefix(key, "LC_") {
				env = append(env, entry)
			}
		}
	}
	return env
}

func resolvePath(parentDir, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	// Keep path components intact for paths that traverse symlinks and "..".
	separator := string(os.PathSeparator)
	return strings.TrimSuffix(parentDir, separator) + separator + path
}

func buildPrompt(req service.GenerateRequest) string {
	if req.SystemText == "" {
		return req.UserText
	}

	return req.SystemText + "\n\n" + req.UserText
}
