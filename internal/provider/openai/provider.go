// Package openai implements the streaming Chat Completions protocol.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	ContextWindow       int  // Zero means unknown.
	MaxInputTokens      int  // Zero means unknown.
	MaxOutputTokens     int  // Zero means unknown.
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
	caps                provider.Capabilities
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
	if cfg.ContextWindow < 0 || cfg.MaxInputTokens < 0 || cfg.MaxOutputTokens < 0 {
		return nil, errors.New("invalid model capability limits")
	}
	if cfg.MaxOutputTokens > 0 {
		cfg.MaxCompletionTokens = min(cfg.MaxCompletionTokens, cfg.MaxOutputTokens)
	}
	if cfg.ContextWindow > 0 && cfg.MaxCompletionTokens >= cfg.ContextWindow {
		return nil, errors.New("generation exhausts context window")
	}
	return &Provider{
		caps:    provider.Capabilities{Model: cfg.Model, Dialect: string(cfg.Dialect), Window: cfg.ContextWindow, Input: cfg.MaxInputTokens, Output: cfg.MaxOutputTokens, Generation: cfg.MaxCompletionTokens, RequiresToolReasoning: cfg.Thinking},
		dialect: cfg.Dialect, endpoint: u.String(), model: cfg.Model, apiKey: cfg.APIKey,
		maxCompletionTokens: cfg.MaxCompletionTokens, thinking: cfg.Thinking,
		client: &http.Client{
			Timeout: 5 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (p *Provider) Capabilities() provider.Capabilities { return p.caps }

type preparedRequest struct {
	owner *Provider
	data  []byte
	sent  bool
}

func (r *preparedRequest) WireBytes() int { return len(r.data) }

// AddedInputBytes verifies the actual frozen wire request, not just a
// normalized history length. All non-message fields and every prior message
// must match, including tools, model settings and private reasoning.
func (r *preparedRequest) AddedInputBytes(previous provider.Prepared) (int, bool) {
	old, ok := previous.(*preparedRequest)
	if !ok || old.owner != r.owner || len(r.data) < len(old.data) {
		return 0, false
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal(old.data, &before) != nil || json.Unmarshal(r.data, &after) != nil || len(before) != len(after) {
		return 0, false
	}
	for key, value := range before {
		if key != "messages" && !bytes.Equal(value, after[key]) {
			return 0, false
		}
	}
	var prefix, messages []json.RawMessage
	if json.Unmarshal(before["messages"], &prefix) != nil || json.Unmarshal(after["messages"], &messages) != nil ||
		len(prefix) == 0 || len(messages) < len(prefix) {
		return 0, false
	}
	for i, message := range prefix {
		if !bytes.Equal(message, messages[i]) {
			return 0, false
		}
	}
	// Charge every incremental wire byte plus 32 tokens per new message
	// for hidden framing and token-boundary uncertainty. The engine also
	// retains its fixed 256-token budget reserve.
	return len(r.data) - len(old.data) + 32*(len(messages)-len(prefix)), true
}
func (r *preparedRequest) Send(ctx context.Context) (provider.Stream, error) {
	if r.sent {
		return nil, errors.New("prepared request already dispatched")
	}
	r.sent = true
	return r.owner.send(ctx, r.data)
}

func (p *Provider) Prepare(req provider.CompletionRequest) (provider.Prepared, error) {
	data, err := encodeRequest(p.dialect, p.model, p.maxCompletionTokens, req, p.thinking)
	if err != nil {
		if errors.Is(err, provider.ErrRequestLimit) {
			return nil, err
		}
		return nil, &provider.Failure{Kind: provider.FailureInvalid, Message: err.Error()}
	}
	return &preparedRequest{owner: p, data: data}, nil
}

func (p *Provider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := p.Prepare(req)
	if err != nil {
		return nil, err
	}
	return r.Send(ctx)
}

func (p *Provider) send(ctx context.Context, data []byte) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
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
		return nil, &provider.Failure{Kind: provider.FailureTransient, Message: "model HTTP request failed"}
	}
	if resp.StatusCode != http.StatusOK {
		// Only a recognized machine-readable code confirms context overflow.
		// Never expose arbitrary provider error bodies or their messages.
		var detail struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		resp.Body.Close()
		if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
			json.Unmarshal(data, &detail) == nil && detail.Error.Code == "context_length_exceeded" {
			return nil, &provider.Failure{Kind: provider.FailureContext, Message: "provider confirmed context overflow"}
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			value := strings.TrimSpace(resp.Header.Get("Retry-After"))
			if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
				return nil, &provider.Failure{Kind: provider.FailureRate, Message: fmt.Sprintf("model rate limit (HTTP 429); retry after %d seconds", seconds)}
			}
			if when, err := http.ParseTime(value); err == nil {
				return nil, &provider.Failure{Kind: provider.FailureRate, Message: fmt.Sprintf("model rate limit (HTTP 429); retry at %s", when.UTC().Format(time.RFC3339))}
			}
			return nil, &provider.Failure{Kind: provider.FailureRate, Message: "model rate limit (HTTP 429)"}
		}
		kind := provider.FailureUnknown
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			kind = provider.FailureAuth
		case resp.StatusCode == http.StatusForbidden:
			kind = provider.FailurePermission
		case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity:
			kind = provider.FailureInvalid
		case resp.StatusCode >= 500:
			kind = provider.FailureTransient
		}
		return nil, &provider.Failure{Kind: kind, Message: fmt.Sprintf("model HTTP status %d", resp.StatusCode)}
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		resp.Body.Close()
		return nil, &provider.Failure{Kind: provider.FailureIncomplete, Message: "model response is not an event stream"}
	}
	return newStream(ctx, resp.Body, p.thinking), nil
}
