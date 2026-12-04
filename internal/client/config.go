package client

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

type config struct {
	dialect         openai.Dialect
	model           string
	key             string
	cwd             string
	mode            tool.Mode
	prompt          string
	home            string
	resume          string
	latest          bool
	printTranscript bool
	contextBytes    int
	history         []provider.Message
	instructions    string
	thinking        bool
	startupCheck    func(context.Context, string) string
}

type localSettings struct {
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	Mode         string `json:"mode"`
	ContextBytes int    `json:"context_bytes"`
	Thinking     bool   `json:"thinking"`
}

func loadSettings(home string) (localSettings, error) {
	var settings localSettings
	path := filepath.Join(home, "settings.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return settings, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<10 {
		return settings, errors.New("settings.json must be a small regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return settings, err
	}
	defer f.Close()
	decoder := json.NewDecoder(io.LimitReader(f, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return settings, errors.New("invalid settings.json")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return settings, errors.New("invalid trailing settings data")
	}
	if settings.Mode == string(tool.ModeFullAccess) {
		return settings, errors.New("full-access requires explicit --mode flag")
	}
	return settings, nil
}

func parseConfig(args []string, getenv func(string) string, diagnostics io.Writer) (config, error) {
	return parseConfigWithCredentials(args, getenv, diagnostics, nil)
}

func parseConfigWithCredentials(args []string, getenv func(string) string, diagnostics io.Writer, lookup credentialLookup) (config, error) {
	home := getenv("GOCODE_HOME")
	if home == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return config{}, err
		}
		home = filepath.Join(dir, "gocode")
	}
	settings, err := loadSettings(home)
	if err != nil {
		return config{}, err
	}
	providerName := getenv("GOCODE_PROVIDER")
	if providerName == "" {
		providerName = settings.Provider
	}
	if providerName == "" {
		providerName = string(openai.DialectOpenAI)
	}
	modelName := getenv("GOCODE_MODEL")
	if modelName == "" {
		modelName = settings.Model
	}
	modeName := settings.Mode
	if modeName == "" {
		modeName = string(tool.ModeDefault)
	}
	budget := settings.ContextBytes
	if budget == 0 {
		budget = agent.DefaultContextBytes
	}
	flags := flag.NewFlagSet("gocode", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	selected := flags.String("provider", providerName, "model provider: openai or deepseek")
	model := flags.String("model", modelName, "model name")
	cwd := flags.String("cwd", ".", "workspace directory")
	mode := flags.String("mode", modeName, "permission mode: default, read-only, full-access")
	resume := flags.String("resume", "", "resume session by ID")
	latest := flags.Bool("continue", false, "resume latest workspace session")
	contextBytes := flags.Int("context-bytes", budget, "normalized request byte limit")
	printTranscript := flags.Bool("print-transcript", false, "print the retained conversation to terminal scrollback after interactive exit")
	thinking := flags.Bool("thinking", settings.Thinking, "enable DeepSeek provider reasoning")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: gocode [--cwd dir] [options] [prompt]")
		fmt.Fprintln(diagnostics, "       gocode update | gocode --version")
		flags.PrintDefaults()
		fmt.Fprintln(diagnostics, "Without a prompt, launch the interactive TUI. One-shot default mode denies writes and shell.")
	}
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	prompt := strings.TrimSpace(strings.Join(flags.Args(), " "))
	if *latest && *resume != "" {
		return config{}, errors.New("--continue and --resume are mutually exclusive")
	}
	if *resume != "" && !sessionID.MatchString(*resume) {
		return config{}, errors.New("invalid session ID")
	}
	if *contextBytes < 1 || *contextBytes > agent.DefaultContextBytes {
		return config{}, errors.New("invalid context byte budget")
	}
	cfg := config{dialect: openai.Dialect(*selected), model: *model, mode: tool.Mode(*mode), prompt: prompt,
		home: home, resume: *resume, latest: *latest, printTranscript: *printTranscript, contextBytes: *contextBytes, thinking: *thinking}
	cfg.key, err = resolveCredential(cfg.dialect, "", getenv, lookup)
	if err != nil {
		return config{}, err
	}
	if cfg.thinking && !cfg.dialect.SupportsThinking() {
		return config{}, errors.New("--thinking is supported only for DeepSeek")
	}
	if cfg.dialect == openai.DialectDeepSeek && cfg.model == "" {
		cfg.model = "deepseek-flash"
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
		if openai.IsCredentialEnv(key) {
			continue
		}
		result = append(result, entry)
	}
	return result
}
