package evaluation

import (
	"errors"
	"time"
)

// Separate limits intentionally have different scopes. Candidate timeout is
// shared by runner and core; shell and grader timeouts are per operation.
const (
	DefaultRepeats          = 3
	MaxRepeats              = 10
	DefaultCandidateSeconds = 180
	DefaultToolLimit        = 30
	MaxToolLimit            = 64
	ModelTurnLimit          = 32
	ShellTimeout            = 60 * time.Second
	GraderTimeout           = 90 * time.Second
	DefaultOutputTokens     = 4096
)

type Options struct {
	Repeats        int `json:"repeats"`
	TimeoutSeconds int `json:"timeout_seconds"`
	ToolLimit      int `json:"tool_limit"`
}

func DefaultOptions() Options {
	return Options{Repeats: DefaultRepeats, TimeoutSeconds: DefaultCandidateSeconds, ToolLimit: DefaultToolLimit}
}

func (o Options) Validate() error {
	if o.Repeats < 1 || o.Repeats > MaxRepeats || o.TimeoutSeconds < 1 ||
		o.TimeoutSeconds > DefaultCandidateSeconds || o.ToolLimit < 1 || o.ToolLimit > MaxToolLimit {
		return errors.New("invalid evaluation options")
	}
	return nil
}

func (o Options) Runtime() time.Duration { return time.Duration(o.TimeoutSeconds) * time.Second }
