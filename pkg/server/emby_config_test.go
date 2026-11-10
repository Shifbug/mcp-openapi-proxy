package server

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEmbyContainerAPIIntegration(t *testing.T) {
	configPath := "/root/.config/mcp-openapi-proxy/container-apis/apps.json"
	runtime, err := loadMultiAppRuntime(configPath, nil, 10<<20)
	if err != nil {
		t.Fatalf("loadMultiAppRuntime failed: %v", err)
	}

	app, ok := runtime.apps["emby"]
	if !ok {
		t.Fatalf("emby app not found in runtime.apps")
	}

	count := app.catalog.count()
	t.Logf("Emby indexed endpoints: %d", count)
	if count < 400 {
		t.Errorf("expected at least 400 endpoints, got %d", count)
	}

	requiredTools := []string{
		"emby_get_library_mediafolders",
		"emby_post_library_refresh",
		"emby_get_items",
		"emby_get_sessions",
	}

	for _, tool := range requiredTools {
		entry, found := app.catalog.byToolName[tool]
		if !found {
			t.Errorf("required tool %q not found in emby catalog", tool)
		} else {
			t.Logf("Found required tool %s -> %s %s", tool, entry.Endpoint.Method, entry.Endpoint.Path)
		}
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	GenerateMultiAppTools(srv, runtime)
	session := newClientSession(t, srv)

	// Discover all apps
	appsEnv := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{}))
	appsList, ok := appsEnv["apps"].([]any)
	if !ok {
		t.Fatalf("expected apps list, got %#v", appsEnv)
	}
	foundEmby := false
	for _, item := range appsList {
		m := item.(map[string]any)
		if m["app"] == "emby" {
			foundEmby = true
			countVal := int(m["endpointCount"].(float64))
			if countVal < 400 {
				t.Errorf("expected at least 400 endpoints in discover, got %v", countVal)
			}
		}
	}
	if !foundEmby {
		t.Fatalf("emby not listed in multiDiscover apps: %#v", appsList)
	}

	// Discover emby specific operations
	embyDiscover := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{"app": "emby", "q": "MediaFolders"}))
	items, ok := embyDiscover["items"].([]any)
	if !ok || len(items) == 0 {
		t.Fatalf("expected at least one item matching MediaFolders, got %#v", embyDiscover)
	}
	t.Logf("MediaFolders query matched %d items", len(items))

	// Test calling an endpoint via MCP pipeline without API key configured
	// When EMBY_API_KEY is not set or empty, resolver must reject authenticated calls cleanly
	unauthCall := callToolViaSession(t, session, multiCallToolName, map[string]any{
		"app":       "emby",
		"operation": "emby_get_library_mediafolders",
	})
	if !unauthCall.IsError {
		t.Errorf("expected authenticated call without key to return error, got %+v", unauthCall)
	} else {
		t.Logf("Unauthenticated call cleanly returned expected error: %+v", unauthCall)
	}

	// Test calling Emby with configured test key through MCP pipeline
	// This proves end-to-end HTTP transport to Emby Server
	t.Setenv("EMBY_API_KEY", "test-auth-probe-key")
	authedProbeCall := callToolViaSession(t, session, multiCallToolName, map[string]any{
		"app":       "emby",
		"operation": "emby_get_library_mediafolders",
	})
	probeEnv := envelopeFromResult(t, authedProbeCall)
	t.Logf("Probe call to Emby returned status: %v, body: %#v", probeEnv["status"], probeEnv["body"])
	// Emby should receive the query parameter api_key=test-auth-probe-key and respond with 401 Unauthorized
	if probeEnv["status"] != float64(401) {
		t.Errorf("expected HTTP 401 from Emby with probe key, got %v", probeEnv["status"])
	}
}
