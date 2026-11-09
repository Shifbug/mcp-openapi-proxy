package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubDockerSession struct {
	tools    []*mcp.Tool
	lastName string
	lastArgs any
}

func (s *stubDockerSession) ListTools(_ context.Context, p *mcp.ListToolsParams) (*mcp.ListToolsResult, error) {
	if p.Cursor == "" {
		return &mcp.ListToolsResult{Tools: s.tools[:1], NextCursor: "next"}, nil
	}
	if p.Cursor == "next" {
		return &mcp.ListToolsResult{Tools: s.tools[1:]}, nil
	}
	return nil, fmt.Errorf("unexpected cursor")
}

func (s *stubDockerSession) CallTool(_ context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	s.lastName = p.Name
	s.lastArgs = p.Arguments
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "upstream-call"}}}, nil
}

func TestDockerBridgePreservesNativeOperations(t *testing.T) {
	child := &stubDockerSession{tools: []*mcp.Tool{
		{Name: "container_list", Description: "List containers"},
		{Name: "image_pull", Description: "Pull image"},
		{Name: "system_ping", Description: "Ping Docker"},
	}}
	bridge, err := newDockerToolBridge(context.Background(), child)
	if err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	AddDockerBridgeTools(srv, bridge)
	session := newClientSession(t, srv)
	names := listToolNames(t, session)
	if len(names) != 2 {
		t.Fatalf("expected exactly 2 exposed tools, got %v", names)
	}
	requireToolNamesContain(t, names, dockerDiscoverToolName, dockerCallToolName)
	first := envelopeFromResult(t, callToolViaSession(t, session, dockerDiscoverToolName, map[string]any{"limit": 2}))
	if first["total"] != float64(3) {
		t.Fatalf("total tools: %#v", first)
	}
	cursor, _ := first["nextCursor"].(string)
	if cursor == "" {
		t.Fatal("missing pagination cursor")
	}
	second := envelopeFromResult(t, callToolViaSession(t, session, dockerDiscoverToolName, map[string]any{"cursor": cursor, "limit": 2}))
	if len(second["items"].([]any)) != 1 {
		t.Fatalf("missing last operation: %#v", second)
	}
	detail := envelopeFromResult(t, callToolViaSession(t, session, dockerDiscoverToolName, map[string]any{"operation": "image_pull"}))
	if detail["operation"] != "image_pull" {
		t.Fatalf("wrong description: %#v", detail)
	}
	result := callToolViaSession(t, session, dockerCallToolName, map[string]any{"operation": "image_pull", "arguments": map[string]any{"repository": "test", "tag": "latest"}})
	if result.IsError {
		t.Fatalf("unexpected upstream failure: %#v", result)
	}
	if child.lastName != "image_pull" {
		t.Fatalf("called wrong native operation: %s", child.lastName)
	}
	args := child.lastArgs.(map[string]any)
	if args["repository"] != "test" || args["tag"] != "latest" {
		t.Fatalf("parameters lost: %#v", args)
	}
}

func TestUnifiedSurfaceExactlyFourTools(t *testing.T) {
	native := &stubDockerSession{tools: []*mcp.Tool{{Name: "system_ping", Description: "ping"}, {Name: "container_inspect", Description: "inspect"}}}
	bridge, err := newDockerToolBridge(context.Background(), native)
	if err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "unified-test"}, nil)
	GenerateMultiAppTools(srv, &multiAppRuntime{apps: map[string]*appRuntime{}})
	AddDockerBridgeTools(srv, bridge)
	names := listToolNames(t, newClientSession(t, srv))
	if len(names) != 4 {
		t.Fatalf("expected four tools, got %d: %v", len(names), names)
	}
	requireToolNamesContain(t, names, multiDiscoverToolName, multiCallToolName, dockerDiscoverToolName, dockerCallToolName)
}
