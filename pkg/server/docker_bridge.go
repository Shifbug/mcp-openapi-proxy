package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	dockerDiscoverToolName = "docker_api_discover"
	dockerCallToolName     = "docker_api_call"
)

// dockerToolSession is implemented by the Docker MCP SDK client session.
// Keeping this interface small also allows tests without a live Docker daemon.
type dockerToolSession interface {
	ListTools(context.Context, *mcp.ListToolsParams) (*mcp.ListToolsResult, error)
	CallTool(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error)
}

type dockerToolBridge struct {
	session dockerToolSession
	catalog map[string]*mcp.Tool
	ordered []*mcp.Tool
}

// connectDockerBridge starts the existing upstream Docker MCP as a stdio child
// of the single unified MCP runtime. No second tunnel identity is created.
func connectDockerBridge(ctx context.Context, executable string) (*dockerToolBridge, func(), error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "unified-docker-bridge", Version: "1.0.0"}, nil)
	cmd := exec.CommandContext(ctx, executable)
	cmd.Stderr = os.Stderr
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("connect upstream Docker MCP: %w", err)
	}
	bridge, err := newDockerToolBridge(ctx, session)
	if err != nil {
		_ = session.Close()
		return nil, nil, err
	}
	return bridge, func() { _ = session.Close() }, nil
}

func newDockerToolBridge(ctx context.Context, session dockerToolSession) (*dockerToolBridge, error) {
	b := &dockerToolBridge{session: session, catalog: make(map[string]*mcp.Tool)}
	cursor := ""
	seen := make(map[string]bool)
	for {
		if seen[cursor] {
			return nil, fmt.Errorf("Docker MCP tools/list repeated cursor")
		}
		seen[cursor] = true
		result, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("list Docker MCP tools: %w", err)
		}
		for _, tool := range result.Tools {
			if tool == nil || tool.Name == "" {
				return nil, fmt.Errorf("Docker MCP listed empty tool")
			}
			if _, exists := b.catalog[tool.Name]; exists {
				return nil, fmt.Errorf("duplicate Docker tool %q", tool.Name)
			}
			b.catalog[tool.Name] = tool
			b.ordered = append(b.ordered, tool)
		}
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	if len(b.catalog) == 0 {
		return nil, fmt.Errorf("Docker MCP listed no operations")
	}
	sort.Slice(b.ordered, func(i, j int) bool { return b.ordered[i].Name < b.ordered[j].Name })
	return b, nil
}

// AddDockerBridgeTools preserves all native Docker tool operations and schemas.
func AddDockerBridgeTools(srv *mcp.Server, bridge *dockerToolBridge) {
	srv.AddTool(&mcp.Tool{
		Name:        dockerDiscoverToolName,
		Description: "List every Docker MCP operation, search by name/description or describe one operation including its original input schema. Pagination does not omit operations.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: mapToJSONSchema(map[string]any{"type": "object", "properties": map[string]any{
			"operation": map[string]any{"type": "string"},
			"q":         map[string]any{"type": "string"},
			"cursor":    map[string]any{"type": "string"},
			"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
		}, "additionalProperties": false}),
	}, bridge.discoverHandler)
	srv.AddTool(&mcp.Tool{
		Name:        dockerCallToolName,
		Description: "Call any Docker MCP operation by its native name, passing its full original arguments object without filtering or reducing SDK/CLI capabilities. Discover its input schema first.",
		InputSchema: mapToJSONSchema(map[string]any{"type": "object", "properties": map[string]any{
			"operation": map[string]any{"type": "string"},
			"arguments": genericArgumentSectionSchema(),
		}, "required": []string{"operation"}, "additionalProperties": false}),
	}, bridge.callHandler)
}

func (b *dockerToolBridge) discoverHandler(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := decodeArguments(req)
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	name, err := optionalStringArg(args, "operation")
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	if name != "" {
		t, ok := b.catalog[name]
		if !ok {
			return errorResult("unknown_operation", fmt.Sprintf("Docker operation %q does not exist", name), nil), nil
		}
		return toolResult(map[string]any{"operation": t.Name, "description": t.Description, "inputSchema": t.InputSchema, "outputSchema": t.OutputSchema, "annotations": t.Annotations}, false), nil
	}
	q, err := optionalStringArg(args, "q")
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	cursor, err := optionalStringArg(args, "cursor")
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	limit := 50
	if raw, ok := args["limit"]; ok {
		number, ok := raw.(float64)
		if !ok || number != float64(int(number)) || number < 1 || number > 200 {
			return errorResult("invalid_arguments", "limit must be an integer from 1 to 200", nil), nil
		}
		limit = int(number)
	}
	matches := make([]*mcp.Tool, 0, len(b.ordered))
	for _, t := range b.ordered {
		if q == "" || strings.Contains(strings.ToLower(t.Name+" "+t.Description), strings.ToLower(q)) {
			matches = append(matches, t)
		}
	}
	start, err := decodeListCursor(cursor)
	if err != nil || start < 0 || start > len(matches) {
		return errorResult("invalid_cursor", "cursor is invalid or outside the result set", nil), nil
	}
	end := start + limit
	if end > len(matches) {
		end = len(matches)
	}
	items := make([]map[string]any, 0, end-start)
	for _, t := range matches[start:end] {
		summary := strings.TrimSpace(strings.SplitN(t.Description, "\n", 2)[0])
		items = append(items, map[string]any{"operation": t.Name, "description": summary, "annotations": t.Annotations})
	}
	next := ""
	if end < len(matches) {
		next = encodeListCursor(end)
	}
	return toolResult(map[string]any{"total": len(matches), "items": items, "nextCursor": next}, false), nil
}

func (b *dockerToolBridge) callHandler(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := decodeArguments(req)
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	operation, err := requiredStringArg(args, "operation")
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	if _, exists := b.catalog[operation]; !exists {
		return errorResult("unknown_operation", fmt.Sprintf("Docker operation %q does not exist", operation), nil), nil
	}
	params := map[string]any{}
	if raw, ok := args["arguments"]; ok {
		m, ok := raw.(map[string]any)
		if !ok {
			return errorResult("invalid_arguments", "arguments must be an object", nil), nil
		}
		params = m
	}
	// The upstream MCP validates the original operation's full JSON Schema.
	// Forward its complete content, structured results and error flag unchanged.
	return b.session.CallTool(ctx, &mcp.CallToolParams{Name: operation, Arguments: params})
}
