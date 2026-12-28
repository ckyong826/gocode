package provider

// CompletionRequest is the normalized input to one model interaction.
// Messages and content blocks preserve conversation order. The caller owns
// the input; providers must not mutate it or retain mutable aliases.
// MaxOutputTokens optionally clamps generation output below the adapter default.
type CompletionRequest struct {
	Messages        []Message
	Tools           []ToolDefinition
	MaxOutputTokens int
}

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type Message struct {
	Role    Role
	Content []ContentBlock
}

// UserMessage constructs the first or subsequent user message.
func UserMessage(text string) Message {
	return Message{Role: RoleUser, Content: []ContentBlock{{Kind: ContentText, Text: text}}}
}

type ContentKind string

const (
	ContentText       ContentKind = "text"
	ContentReasoning  ContentKind = "reasoning"
	ContentToolCall   ContentKind = "tool_call"
	ContentToolResult ContentKind = "tool_result"
)

// ContentBlock is a tagged value; only the field selected by Kind is used.
// Text and tool calls may be interleaved in assistant messages. Tool results
// belong to tool messages and refer to a preceding assistant call by ID.
type ContentBlock struct {
	Kind   ContentKind
	Text   string
	Call   ToolCall
	Result ToolResult
}

// ToolDefinition describes a capability, not its implementation or permissions.
// ParametersJSON holds the tool's JSON Schema as immutable text.
type ToolDefinition struct {
	Name           string
	Description    string
	ParametersJSON string
}

// ToolCall is a completed model request, not authorization to execute it.
// ArgumentsJSON holds the complete JSON object; streaming fragments are not calls.
type ToolCall struct {
	ID            string
	Name          string
	ArgumentsJSON string
}

// ToolResult correlates an execution outcome with the original tool call.
// IsError distinguishes failures (including denial) from successful output.
type ToolResult struct {
	CallID  string
	Content string
	IsError bool
}
