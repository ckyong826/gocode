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
	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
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
	sessionID       string
	taskID          string
	agentID         string
	runTokenBudget  int64
	budgetJournal   *journal.Journal
	agentJournal    *journal.Journal
	contextBytes    int
	contextTokens   int
	generation      int
	modelWindow     int
	modelInput      int
	modelOutput     int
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
	data, err := io.ReadAll(io.LimitReader(f, (16<<10)+1))
	if err != nil || len(data) > 16<<10 {
		return settings, errors.New("cannot read settings.json")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return settings, errors.New("invalid settings.json")
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || seen[name] {
			return settings, errors.New("invalid or duplicate settings field")
		}
		switch name {
		case "provider", "model", "mode", "context_bytes", "thinking":
		default:
			return settings, errors.New("unknown settings field")
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || string(value) == "null" {
			return settings, errors.New("invalid settings value")
		}
	}
	if _, err := decoder.Token(); err != nil {
		return settings, errors.New("invalid settings.json")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return settings, errors.New("invalid trailing settings data")
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return settings, errors.New("invalid settings.json")
	}
	return settings, validateSettings(settings)
}

func parseConfig(args []string, getenv func(string) string, diagnostics io.Writer) (config, error) {
	return parseConfigWithCredentials(args, getenv, diagnostics, nil)
}

func parseConfigWithCredentials(args []string, getenv func(string) string, diagnostics io.Writer, lookup credentialLookup) (config, error) {
	cfg, err := readConfigOptions(args, getenv, diagnostics)
	if err != nil {
		return config{}, err
	}
	return completeConfig(cfg, "", getenv, lookup)
}

func completeConfig(cfg config, sessionKey string, getenv func(string) string, lookup credentialLookup) (config, error) {
	if strings.TrimSpace(cfg.model) == "" {
		return config{}, errors.New("model required; run gocode setup or set GOCODE_MODEL or --model")
	}
	key, err := resolveCredential(cfg.dialect, sessionKey, getenv, lookup)
	if err != nil {
		return config{}, err
	}
	cfg.key = key
	return cfg, nil
}

func readConfigOptions(args []string, getenv func(string) string, diagnostics io.Writer) (config, error) {
	home, err := configHome(getenv)
	if err != nil {
		return config{}, err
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
	contextTokens := flags.Int("context-tokens", 0, "local input token cap (0 uses model profile)")
	generation := flags.Int("generation-tokens", 0, "generation allowance (0 uses provider default)")
	runTokenBudget := flags.Int64("run-token-budget", 0, "total token budget per run (0 uses the model allowance)")
	modelWindow := flags.Int("model-window", 0, "verified model context window (0 unknown)")
	modelInput := flags.Int("model-input-tokens", 0, "verified model input limit (0 unknown)")
	modelOutput := flags.Int("model-output-tokens", 0, "verified model output limit (0 unknown)")
	printTranscript := flags.Bool("print-transcript", false, "print the retained conversation to terminal scrollback after interactive exit")
	thinking := flags.Bool("thinking", settings.Thinking, "enable DeepSeek provider reasoning")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: gocode [--cwd dir] [options] [prompt]")
		fmt.Fprintln(diagnostics, "       gocode setup | login [provider] | logout [provider] | config [set model MODEL | test --allow-api-call]")
		fmt.Fprintln(diagnostics, "       gocode update | gocode --version")
		flags.PrintDefaults()
		fmt.Fprintln(diagnostics, "Without a prompt, launch the interactive TUI. One-shot default mode denies writes and shell.")
	}
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	prompt := strings.Join(flags.Args(), " ")
	if strings.TrimSpace(prompt) == "" {
		prompt = ""
	}
	if *latest && *resume != "" {
		return config{}, errors.New("--continue and --resume are mutually exclusive")
	}
	if *resume != "" && !sessionstore.ValidID(*resume) {
		return config{}, errors.New("invalid session ID")
	}
	if *contextBytes < 1 || *contextBytes > agent.DefaultContextBytes {
		return config{}, errors.New("invalid context byte budget")
	}
	if *contextTokens < 0 || *contextTokens > contextengine.MaxExplicitInputTokens || *generation < 0 || *modelWindow < 0 || *modelInput < 0 || *modelOutput < 0 || *runTokenBudget < 0 {
		return config{}, errors.New("invalid model or token budget")
	}
	cfg := config{dialect: openai.Dialect(*selected), model: *model, mode: tool.Mode(*mode), prompt: prompt,
		home: home, resume: *resume, latest: *latest, printTranscript: *printTranscript, contextBytes: *contextBytes, thinking: *thinking,
		contextTokens: *contextTokens, generation: *generation, modelWindow: *modelWindow, modelInput: *modelInput, modelOutput: *modelOutput,
		runTokenBudget: *runTokenBudget}
	switch cfg.dialect {
	case openai.DialectOpenAI, openai.DialectDeepSeek:
	default:
		return config{}, errors.New("unsupported model provider")
	}
	// A saved model belongs to the saved provider, not a flag-selected provider.
	var explicitModel bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "model" {
			explicitModel = true
		}
	})
	if !explicitModel && modelName == "" && (settings.Provider == "" || settings.Provider == *selected) {
		cfg.model = settings.Model
	}
	var explicitThinking bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "thinking" {
			explicitThinking = true
		}
	})
	if !explicitThinking && settings.Provider != "" && settings.Provider != *selected {
		cfg.thinking = false
	}
	if cfg.thinking && !cfg.dialect.SupportsThinking() {
		return config{}, errors.New("--thinking is supported only for DeepSeek")
	}
	if cfg.dialect == openai.DialectDeepSeek && cfg.model == "" {
		cfg.model = "deepseek-flash"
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

// Model limits are operator-supplied, never guessed from a model name.
func (c config) modelProviderConfig() openai.Config {
	return openai.Config{
		Dialect: c.dialect, Model: c.model, APIKey: c.key, Thinking: c.thinking,
		ContextWindow: c.modelWindow, MaxInputTokens: c.modelInput,
		MaxOutputTokens: c.modelOutput, MaxCompletionTokens: c.generation,
	}
}

func (c *config) clearModelProfile() {
	c.modelWindow, c.modelInput, c.modelOutput = 0, 0, 0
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
