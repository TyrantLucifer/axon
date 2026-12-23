package onecontext

import "context"

// ToolSpec describes one OneContext tool exposed through Axon's built-in MCP server.
type ToolSpec struct {
	Name        string
	Description string
	Invoke      func(ctx context.Context, args map[string]any) (any, error)
}

// ContextProvider registers shared memory, session recall, or Feishu context tools into OneContext.
type ContextProvider interface {
	Name() string
	Tools() []ToolSpec
}
