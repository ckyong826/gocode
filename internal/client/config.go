package client

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

type config struct {
	dialect openai.Dialect
	model   string
	key     string
	cwd     string
	mode    tool.Mode
	prompt  string
}

func parseConfig(args []string, getenv func(string) string, diagnostics io.Writer) (config, error) {
	providerName := getenv("GOCODE_PROVIDER")
	if providerName == "" {
		providerName = string(openai.DialectOpenAI)
	}
	flags := flag.NewFlagSet("gocode", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	selected := flags.String("provider", providerName, "model provider: openai or deepseek")
	model := flags.String("model", getenv("GOCODE_MODEL"), "model name")
	cwd := flags.String("cwd", ".", "workspace directory")
	mode := flags.String("mode", string(tool.ModeDefault), "permission mode: default, read-only, full-access")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: gocode [--cwd dir] [--provider name] [--model name] [--mode mode] prompt")
		flags.PrintDefaults()
		fmt.Fprintln(diagnostics, "Default mode denies writes and shell until interactive approvals are implemented.")
	}
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	prompt := strings.TrimSpace(strings.Join(flags.Args(), " "))
	if prompt == "" {
		return config{}, errors.New("prompt required; use --help for usage")
	}
	cfg := config{dialect: openai.Dialect(*selected), model: *model, mode: tool.Mode(*mode), prompt: prompt}
	switch cfg.dialect {
	case openai.DialectOpenAI:
		cfg.key = getenv("OPENAI_API_KEY")
		if strings.TrimSpace(cfg.key) == "" {
			return config{}, errors.New("OPENAI_API_KEY is required")
		}
	case openai.DialectDeepSeek:
		cfg.key = getenv("DEEPSEEK_API_KEY")
		if strings.TrimSpace(cfg.key) == "" {
			return config{}, errors.New("DEEPSEEK_API_KEY is required")
		}
		if cfg.model == "" {
			cfg.model = "deepseek-flash"
		}
	default:
		return config{}, errors.New("provider must be openai or deepseek")
	}
	if strings.TrimSpace(cfg.model) == "" {
		return config{}, errors.New("model required; set GOCODE_MODEL or --model")
	}
	switch cfg.mode {
	case tool.ModeDefault, tool.ModeReadOnly, tool.ModeFullAccess:
	default:
		return config{}, errors.New("mode must be default, read-only or full-access")
	}
	abs, err := filepath.Abs(*cwd)
	if err != nil {
		return config{}, errors.New("invalid workspace directory")
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return config{}, errors.New("workspace must be an existing directory")
	}
	cfg.cwd = abs
	return cfg, nil
}

// The client chooses which credentials its child processes inherit. This
// prevents ordinary environment disclosure, not access by arbitrary OS-user
// commands to other processes or credential stores.
func childEnvironment(env []string) []string {
	result := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "OPENAI_API_KEY") || strings.EqualFold(key, "DEEPSEEK_API_KEY") {
			continue
		}
		result = append(result, entry)
	}
	return result
}
