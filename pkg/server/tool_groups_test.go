package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolGroups_EightScopedToolsWithExistingAuth(t *testing.T) {
	calls := 0
	catalogCalls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer group-test-token" {
			t.Errorf("missing existing bearer authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/native-endpoints" {
			catalogCalls++
			if r.URL.Query().Get("provider") != "router" {
				t.Errorf("wrong native provider: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"catalog_version":1,"endpoints":[
				{"path":"/admin/status?form=all","methods":["READ"],"verification":"live","facade_rest":["GET /v1/router/status"],"router_evidence":{"http_methods":["POST"]}},
				{"path":"/admin/%prefix%_network?form=mesh","methods":[],"verification":"source","router_evidence":{"resolved_path":"/admin/easymesh_network?form=mesh","operation_status":"unknown"}}
			]}`))
			return
		}
		calls++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer remote.Close()
	t.Setenv("GROUP_TEST_TOKEN", "group-test-token")
	dir := t.TempDir()
	specBody := `{"openapi":"3.0.3","info":{"title":"Test","version":"1"},"components":{"securitySchemes":{"HTTPBearer":{"type":"http","scheme":"bearer"}}},"security":[{"HTTPBearer":[]}],"paths":{` +
		`"/v1/adguard/status":{"get":{"operationId":"adguardStatus","responses":{"200":{"description":"ok"}}}},` +
		`"/v1/router/status":{"get":{"operationId":"routerStatus","responses":{"200":{"description":"ok"}}}},` +
		`"/v1/lucky/status":{"get":{"operationId":"luckyStatus","responses":{"200":{"description":"ok"}}}},` +
		`"/v1/tailscale/dns":{"get":{"operationId":"tailscaleDns","responses":{"200":{"description":"ok"}}}},` +
		`"/v1/devices":{"get":{"operationId":"devices","responses":{"200":{"description":"ok"}}}},` +
		`"/v1/native-endpoints":{"get":{"operationId":"catalog","responses":{"200":{"description":"ok"}}}},` +
		`"/healthz":{"get":{"operationId":"health","responses":{"200":{"description":"ok"}}}}` +
		`}}`
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), []byte(specBody), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := AppsConfig{Apps: map[string]AppDefinition{
		"hnc": {Spec: "spec.json", BaseURL: remote.URL, AllowInsecureHTTP: true, Credentials: map[string]AppCredentialEnvRef{"HTTPBearer": {TokenEnv: "GROUP_TEST_TOKEN"}}},
	}, ToolGroups: map[string]ToolGroupDefinition{
		"agh":       {App: "hnc", PathPrefixes: []string{"/v1/adguard/"}, ExactPaths: []string{"/healthz"}},
		"tplink":    {App: "hnc", PathPrefixes: []string{"/v1/router/"}, ExactPaths: []string{"/v1/devices", "/healthz", "/v1/native-endpoints"}, NativeByDefault: true},
		"lucky":     {App: "hnc", PathPrefixes: []string{"/v1/lucky/"}},
		"tailscale": {App: "hnc", PathPrefixes: []string{"/v1/tailscale/"}},
	}}
	cfgBytes, _ := json.Marshal(cfg)
	cfgFile := filepath.Join(dir, "apps.json")
	if err := os.WriteFile(cfgFile, cfgBytes, 0600); err != nil {
		t.Fatal(err)
	}
	runtime, err := loadMultiAppRuntime(cfgFile, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	GenerateMultiAppTools(srv, runtime)
	session := newClientSession(t, srv)
	names := listToolNames(t, session)
	if len(names) != 8 {
		t.Fatalf("tool names count=%d: %v", len(names), names)
	}
	requireToolNamesContain(t, names, "agh_list", "agh_execute", "tplink_list", "tplink_execute", "lucky_list", "lucky_execute", "tailscale_list", "tailscale_execute")
	for _, group := range []string{"agh", "tplink", "lucky", "tailscale"} {
		args := map[string]any{}
		if group == "tplink" {
			args["native"] = false
		}
		r := envelopeFromResult(t, callToolViaSession(t, session, group+"_list", args))
		for _, obj := range r["items"].([]any) {
			ep := obj.(map[string]any)["path"].(string)
			if !runtime.toolGroups[group].allows(ep) {
				t.Errorf("%s leaked %s", group, ep)
			}
		}
	}
	good := callToolViaSession(t, session, "agh_execute", map[string]any{"method": "GET", "request_path": "/v1/adguard/status"})
	if good.IsError {
		t.Fatalf("expected successful scoped read: %#v", good)
	}
	if calls != 1 {
		t.Fatalf("expected one upstream request, got %d", calls)
	}
	forbidden := callToolViaSession(t, session, "agh_execute", map[string]any{"method": "GET", "request_path": "/v1/tailscale/dns"})
	if !forbidden.IsError || calls != 1 {
		t.Fatal("cross-service raw path reached upstream")
	}
	forbidden = callToolViaSession(t, session, "agh_execute", map[string]any{"operation": "hnc_get_v1_router_status"})
	if !forbidden.IsError || calls != 1 {
		t.Fatal("cross-service indexed operation reached upstream")
	}
	forbidden = callToolViaSession(t, session, "agh_execute", map[string]any{"method": "GET", "request_path": "/v1/adguard/%2e%2e/router/status"})
	if !forbidden.IsError || calls != 1 {
		t.Fatal("encoded traversal reached upstream")
	}
	described := callToolViaSession(t, session, "agh_list", map[string]any{"operation": "hnc_get_v1_router_status"})
	if !described.IsError {
		t.Fatal("cross-service describe allowed")
	}
	if !strings.Contains(strings.Join(names, ","), "tailscale_list") {
		t.Fatal("missing tailscale group")
	}
	if catalogCalls != 0 {
		t.Fatal("facade lists should not fetch the native catalog")
	}
	first := envelopeFromResult(t, callToolViaSession(t, session, "tplink_list", map[string]any{"limit": 1}))
	item := first["items"].([]any)[0].(map[string]any)
	ids := item["indexed_facade_operations"].([]any)
	if item["execution"] != "facade" || len(ids) != 1 || ids[0] != "hnc_get_v1_router_status" {
		t.Fatal("missing executable facade mapping")
	}
	second := envelopeFromResult(t, callToolViaSession(t, session, "tplink_list", map[string]any{"limit": 1, "cursor": first["nextCursor"]}))
	if second["items"].([]any)[0].(map[string]any)["execution"] != "catalog_only" {
		t.Fatal("native-only path unexpectedly executable")
	}
	matched := envelopeFromResult(t, callToolViaSession(t, session, "tplink_list", map[string]any{"q": "easymesh_network", "method": "unknown"}))
	if len(matched["items"].([]any)) != 1 {
		t.Fatal("missing resolved-path or unknown-operation match")
	}
	describe := callToolViaSession(t, session, "tplink_list", map[string]any{"operation": "hnc_get_v1_router_status"})
	if describe.IsError || catalogCalls != 3 {
		t.Fatal("facade operation description should not fetch the native catalog")
	}
	denied := callToolViaSession(t, session, "tplink_execute", map[string]any{"method": "POST", "request_path": "/admin/easymesh_network?form=mesh"})
	if !denied.IsError || calls != 1 {
		t.Fatal("native path escaped the facade")
	}
}

// Native mode looks up the source catalog through the authenticated HNC backend.
// It does not register new executable tools for discovery-only paths.
func TestToolGroups_NativeCatalogDiscoveryDoesNotEnableUnsafeCalls(t *testing.T) {
	hits := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer native-test-token" {
			t.Error("missing auth")
		}
		if r.URL.Path != "/v1/native-endpoints" || r.URL.Query().Get("provider") != "adguard_home" {
			t.Errorf("unexpected upstream request: %s %s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"providers":{"adguard_home":{"version":"v1.0.0"}},"endpoints":[{"path":"/control/status","provider":"adguard_home","methods":["GET"],"verification":"live","source_kind":"official_openapi","facade_rest":["GET /v1/adguard/status"]},{"path":"/control/querylog","provider":"adguard_home","methods":["GET"],"verification":"source","source_kind":"official_openapi","facade_rest":["GET /v1/adguard/querylog"]},{"path":"/control/querylog_clear","provider":"adguard_home","methods":["POST"],"verification":"source","source_kind":"official_openapi","facade_rest":[]}]}`))
	}))
	defer remote.Close()
	t.Setenv("NATIVE_TEST_TOKEN", "native-test-token")
	dir := t.TempDir()
	spec := `{"openapi":"3.0.3","info":{"title":"test","version":"1"},"components":{"securitySchemes":{"HTTPBearer":{"type":"http","scheme":"bearer"}}},"security":[{"HTTPBearer":[]}],"paths":{"/v1/native-endpoints":{"get":{"operationId":"catalog","responses":{"200":{"description":"ok"}}}}}}`
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), []byte(spec), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := AppsConfig{Apps: map[string]AppDefinition{"hnc": {Spec: "spec.json", BaseURL: remote.URL, AllowInsecureHTTP: true, Credentials: map[string]AppCredentialEnvRef{"HTTPBearer": {TokenEnv: "NATIVE_TEST_TOKEN"}}}}, ToolGroups: map[string]ToolGroupDefinition{"agh": {App: "hnc", PathPrefixes: []string{"/v1/adguard/"}}}}
	b, _ := json.Marshal(cfg)
	f := filepath.Join(dir, "apps.json")
	if err := os.WriteFile(f, b, 0600); err != nil {
		t.Fatal(err)
	}
	runtime, err := loadMultiAppRuntime(f, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	GenerateMultiAppTools(srv, runtime)
	session := newClientSession(t, srv)
	listed := callToolViaSession(t, session, "agh_list", map[string]any{"native": true, "q": "querylog", "limit": 1})
	if listed.IsError {
		t.Fatalf("native lookup failed: %#v", listed)
	}
	body := envelopeFromResult(t, listed)
	if body["total"] != float64(2) && body["total"] != 2 {
		t.Fatalf("unexpected total %#v", body)
	}
	items := body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["path"] != "/control/querylog" {
		t.Fatalf("unexpected page: %#v", items)
	}
	if body["nextCursor"] == "" {
		t.Fatal("pagination missing")
	}
	listed2 := callToolViaSession(t, session, "agh_list", map[string]any{"native": true, "q": "querylog", "limit": 1, "cursor": body["nextCursor"]})
	if listed2.IsError {
		t.Fatal("second native page failed")
	}
	if envelopeFromResult(t, listed2)["items"].([]any)[0].(map[string]any)["execution"] != "catalog_only" {
		t.Fatal("catalog-only route unexpectedly executable")
	}
	denied := callToolViaSession(t, session, "agh_execute", map[string]any{"method": "POST", "request_path": "/control/querylog_clear"})
	if !denied.IsError || hits != 2 {
		t.Fatal("native POST escaped scoped facade")
	}
}
