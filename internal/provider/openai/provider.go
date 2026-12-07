// Package openai implements the streaming Chat Completions protocol.
package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
)

const defaultEndpoint = "https://api.openai.com/v1/chat/completions"
const deepSeekEndpoint = "https://api.deepseek.com/chat/completions"
const maxRequestBytes = 8 << 20

var ErrProtocol = errors.New("invalid or incomplete model stream")

// Dialect selects the small wire-format differences of a compatible API.
// It is trusted client configuration, not inferred from the model name.
type Dialect string

const (
	DialectOpenAI   Dialect = "openai"
	DialectDeepSeek Dialect = "deepseek"
)

type Config struct {
	Dialect             Dialect // Zero selects OpenAI.
	Endpoint            string  // Full Chat Completions URL; empty selects dialect default.
	Model               string
	APIKey              string
	MaxCompletionTokens int  // Zero selects 8192.
	Thinking            bool // Opt-in DeepSeek reasoning stream.
}

type Provider struct {
	dialect             Dialect
	endpoint            string
	model               string
	apiKey              string
	maxCompletionTokens int
	thinking            bool
	client              *http.Client
}

var _ provider.Provider = (*Provider)(nil)

func New(cfg Config) (*Provider, error) {
	if cfg.Dialect == "" {
		cfg.Dialect = DialectOpenAI
	}
	if _, err := cfg.Dialect.credentialEnv(); err != nil {
		return nil, err
	}
	if cfg.Thinking && !cfg.Dialect.SupportsThinking() {
		return nil, errors.New("thinking mode is supported only for DeepSeek")
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = defaultEndpoint
		if cfg.Dialect == DialectDeepSeek {
			cfg.Endpoint = deepSeekEndpoint
		}
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return nil, errors.New("invalid model endpoint")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return nil, errors.New("model endpoint requires HTTPS (except loopback)")
	}
	if strings.TrimSpace(cfg.Model) == "" || strings.TrimSpace(cfg.APIKey) == "" || strings.ContainsAny(cfg.APIKey, "\r\n") {
		return nil, errors.New("model and API key are required")
	}
	if cfg.MaxCompletionTokens == 0 {
		cfg.MaxCompletionTokens = 8192
	}
	if cfg.MaxCompletionTokens < 1 || cfg.MaxCompletionTokens > 32768 {
		return nil, errors.New("invalid completion token limit")
	}
	var transport http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := base.Clone()
		cloned.MaxIdleConnsPerHost = 8
		cloned.IdleConnTimeout = 90 * time.Second
		cloned.ForceAttemptHTTP2 = true
		transport = cloned
	}
	return &Provider{
		dialect: cfg.Dialect, endpoint: u.String(), model: cfg.Model, apiKey: cfg.APIKey,
		maxCompletionTokens: cfg.MaxCompletionTokens, thinking: cfg.Thinking,
		client: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (p *Provider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := encodeRequest(p.dialect, p.model, p.maxCompletionTokens, req, p.thinking)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("cannot construct model request")
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	resp, err := p.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Do not expose request URLs, credentials or response bodies.
		return nil, errors.New("model HTTP request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			value := strings.TrimSpace(resp.Header.Get("Retry-After"))
			if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
				return nil, fmt.Errorf("model rate limit (HTTP 429); retry after %d seconds", seconds)
			}
			if when, err := http.ParseTime(value); err == nil {
				return nil, fmt.Errorf("model rate limit (HTTP 429); retry at %s", when.UTC().Format(time.RFC3339))
			}
			return nil, errors.New("model rate limit (HTTP 429)")
		}
		return nil, fmt.Errorf("model HTTP status %d", resp.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		resp.Body.Close()
		return nil, errors.New("model response is not an event stream")
	}
	return newStream(ctx, resp.Body, p.thinking), nil
}
