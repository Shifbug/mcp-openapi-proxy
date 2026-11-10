package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rendis/mcp-openapi-proxy/pkg/auth"
	"github.com/rendis/mcp-openapi-proxy/pkg/client"
	"github.com/rendis/mcp-openapi-proxy/pkg/spec"
)

func TestDynamicContainerAPIsLiveRefreshAndRawCalls(t *testing.T) {
	var mu sync.Mutex
	version := 1
	failSpec := false
	var seenMethod, seenPath, seenQuery, seenAuth, seenBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/swagger.json" {
			mu.Lock()
			v, fail := version, failSpec
			mu.Unlock()
			if fail {
				http.Error(w, "temporarily unavailable", http.StatusBadGateway)
				return
			}
			paths := `"/v1/old": {"get": {"responses": {"200": {"description": "ok"}}}}`
			if v >= 2 {
				paths += `,"/v1/new": {"get": {"responses": {"200": {"description": "ok"}}}}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"openapi":"3.0.3","info":{"title":"Live", "version":"1"}, "paths":{%s}}`, paths)
			return
		}
		b := make([]byte, r.ContentLength)
		if len(b) > 0 {
			_, _ = r.Body.Read(b)
		}
		mu.Lock()
		seenMethod, seenPath, seenQuery, seenAuth, seenBody = r.Method, r.URL.Path, r.URL.Query().Get("extra"), r.Header.Get("X-Api-Key"), string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	t.Setenv("DYNAMIC_TEST_API_KEY", "test-only-not-secret")
	defs := map[string]auth.CredentialEnvRefs{"apiKey": {KeyEnv: "DYNAMIC_TEST_API_KEY"}}
	reqs := []spec.SecurityRequirement{{Schemes: []spec.SecurityInfo{{Name: "apiKey", Type: "apiKey", In: "header", ParameterName: "X-Api-Key"}}}}
	cfg := Config{BaseURL: server.URL, AllowInsecureHTTP: true}
	app := &appRuntime{name: "test", cfg: cfg, httpClient: client.New(nil, 1<<20),
		authResolver:    auth.NewResolverWithCredentialEnv("test", defs),
		defaultSecurity: reqs, liveSpecURL: server.URL + "/swagger.json",
		catalog: newEndpointCatalog([]spec.Endpoint{{Path: "/v1/old", Method: "GET", SecurityRequirements: reqs}}, "test", false),
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	GenerateMultiAppTools(srv, &multiAppRuntime{apps: map[string]*appRuntime{"test": app}})
	session := newClientSession(t, srv)
	if len(listToolNames(t, session)) != 2 {
		t.Fatal("MCP tool count changed")
	}
	first := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{"app": "test"}))
	if first["source"] != "local_snapshot" {
		t.Fatalf("expected static baseline before explicit refresh: %#v", first)
	}
	if len(first["items"].([]any)) != 1 {
		t.Fatal("initial catalog count mismatch")
	}
	// Discovery and ordinary calls must not contact the live spec source,
	// even when the application's published version has changed.
	mu.Lock()
	version = 2
	mu.Unlock()
	unchanged := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{"app": "test"}))
	if unchanged["source"] != "local_snapshot" || len(unchanged["items"].([]any)) != 1 {
		t.Fatalf("implicit live refresh changed the static catalog: %#v", unchanged)
	}
	refreshed := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{"app": "test", "refresh": true}))
	if len(refreshed["items"].([]any)) != 2 || refreshed["source"] != "live_openapi" {
		t.Fatalf("manual live refresh did not expose candidate: %#v", refreshed)
	}
	raw := callToolViaSession(t, session, multiCallToolName, map[string]any{
		"app": "test", "method": "POST", "request_path": "/v1/new",
		"query": map[string]any{"extra": "added-after-upgrade"},
		"body":  map[string]any{"hello": "world"},
	})
	if raw.IsError {
		t.Fatalf("raw HTTP call rejected: %#v", raw)
	}
	mu.Lock()
	if seenMethod != "POST" || seenPath != "/v1/new" || seenQuery != "added-after-upgrade" || seenAuth != "test-only-not-secret" || !strings.Contains(seenBody, "hello") {
		t.Errorf("raw HTTP lost method/path/query/auth/body: %s %s %s %s %s", seenMethod, seenPath, seenQuery, seenAuth, seenBody)
	}
	failSpec = true
	mu.Unlock()
	fallback := envelopeFromResult(t, callToolViaSession(t, session, multiDiscoverToolName, map[string]any{"app": "test", "refresh": true}))
	if len(fallback["items"].([]any)) != 2 || fallback["refreshError"] == "" {
		t.Fatalf("failed refresh did not preserve last good spec: %#v", fallback)
	}
	bad := callToolViaSession(t, session, multiCallToolName, map[string]any{"app": "test", "method": "GET", "request_path": "//attacker.invalid/path"})
	if !bad.IsError {
		t.Fatal("raw URL escaped configured app base")
	}
	invalid := callToolViaSession(t, session, multiCallToolName, map[string]any{"app": "test", "method": "GET", "request_path": "/%2e%2e/secret"})
	if !invalid.IsError {
		t.Fatal("raw path traversal accepted")
	}
}

func TestRawPathValidationAndLocalSnapshotRefresh(t *testing.T) {
	for _, path := range []string{"http://elsewhere.invalid/api", "//elsewhere.invalid", "/a/../b", "/%2e%2e/secret", "/a?x=1", "/a#fragment", "/%0d%0aHost:bad"} {
		if err := validateRawPath(path); err == nil {
			t.Errorf("unexpectedly accepted dangerous raw path %q", path)
		}
	}
	for _, path := range []string{"/api/v3/system/status", "/new_feature/endpoint", "/api/v1/{id}"} {
		if err := validateRawPath(path); err != nil {
			t.Errorf("rejected legitimate endpoint %q: %v", path, err)
		}
	}
	file := filepath.Join(t.TempDir(), "openapi.json")
	write := func(v int) {
		paths := `"/v1/old":{"get":{"responses":{"200":{"description":"ok"}}}}`
		if v > 1 {
			paths += `,"/v1/new":{"get":{"responses":{"200":{"description":"ok"}}}}`
		}
		specBody := fmt.Sprintf(`{"openapi":"3.0.3","info":{"title":"Local","version":"1"},"paths":{%s}}`, paths)
		if err := os.WriteFile(file, []byte(specBody), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(1)
	endpoints, _, err := spec.LoadSpec(file, false)
	if err != nil {
		t.Fatal(err)
	}
	app := &appRuntime{name: "test", specSource: file, catalog: newEndpointCatalog(endpoints, "test", false)}
	if app.snapshot().count() != 1 {
		t.Fatal("wrong initial count")
	}
	write(2)
	if refreshError := app.refreshCatalog(true); refreshError != "" {
		t.Fatal(refreshError)
	}
	if app.snapshot().count() != 2 || app.sourceKind() != "local_snapshot" {
		t.Fatalf("local spec did not refresh: %d %s", app.snapshot().count(), app.sourceKind())
	}
}
