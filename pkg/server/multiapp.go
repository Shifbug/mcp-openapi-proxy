package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rendis/mcp-openapi-proxy/pkg/auth"
	"github.com/rendis/mcp-openapi-proxy/pkg/client"
	"github.com/rendis/mcp-openapi-proxy/pkg/spec"
)

const (
	multiDiscoverToolName = "container_api_discover"
	multiCallToolName     = "container_api_call"
)

var nativeCatalogProviders = map[string]string{"agh": "adguard_home", "tplink": "router", "lucky": "lucky"}

// AppsConfig is the on-disk configuration for multi-app mode.
type AppsConfig struct {
	Apps       map[string]AppDefinition       `json:"apps"`
	ToolGroups map[string]ToolGroupDefinition `json:"tool_groups,omitempty"`
}

// ToolGroupDefinition binds two service-specific tools to a subset of one app.
type ToolGroupDefinition struct {
	App             string   `json:"app"`
	PathPrefixes    []string `json:"path_prefixes,omitempty"`
	ExactPaths      []string `json:"exact_paths,omitempty"`
	NativeByDefault bool     `json:"native_by_default,omitempty"`
}

type toolGroup struct {
	name            string
	app             string
	pathPrefixes    []string
	exactPaths      map[string]bool
	nativeByDefault bool
}

func (g *toolGroup) allows(path string) bool {
	if g == nil {
		return true
	}
	if g.exactPaths[path] {
		return true
	}
	for _, prefix := range g.pathPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// AppDefinition describes one OpenAPI-backed application without containing
// secret values. Credential fields are environment-variable references only.
type AppDefinition struct {
	Spec               string                         `json:"spec"`
	LiveSpecURL        string                         `json:"live_spec_url,omitempty"`
	BaseURL            string                         `json:"base_url,omitempty"`
	BaseURLEnv         string                         `json:"base_url_env,omitempty"`
	SkipSpecValidation bool                           `json:"skip_spec_validation,omitempty"`
	ExcludeDeprecated  bool                           `json:"exclude_deprecated,omitempty"`
	AllowInsecureHTTP  bool                           `json:"allow_insecure_http,omitempty"`
	Credentials        map[string]AppCredentialEnvRef `json:"credentials,omitempty"`
}

// AppCredentialEnvRef maps one OpenAPI security scheme to environment-variable
// names. No credential values are stored in AppsConfig.
type AppCredentialEnvRef struct {
	KeyEnv      string `json:"key_env,omitempty"`
	TokenEnv    string `json:"token_env,omitempty"`
	UsernameEnv string `json:"username_env,omitempty"`
	PasswordEnv string `json:"password_env,omitempty"`
}

type appRuntime struct {
	name             string
	catalog          *endpointCatalog
	specSource       string
	liveSpecURL      string
	refreshMu        sync.Mutex
	catalogMu        sync.RWMutex
	defaultSecurity  []spec.SecurityRequirement
	liveActive       bool
	refreshAttempted bool
	cfg              Config
	httpClient       *client.Client
	authResolver     *auth.Resolver
}

type multiAppRuntime struct {
	apps       map[string]*appRuntime
	toolGroups map[string]*toolGroup
}

// RunMultiApp loads multiple OpenAPI specs and exposes a fixed two-tool MCP
// surface regardless of application count.
func RunMultiApp(configPath string, extraHeaders map[string]string, maxBodyBytes int64) error {
	runtime, err := loadMultiAppRuntime(configPath, extraHeaders, maxBodyBytes)
	if err != nil {
		return err
	}

	srv := mcp.NewServer(
		&mcp.Implementation{Name: "mcp-openapi-proxy", Version: "0.1.0"},
		nil,
	)
	GenerateMultiAppTools(srv, runtime)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	endpointCount := 0
	for _, app := range runtime.apps {
		endpointCount += app.catalog.count()
	}
	toolCount := 2
	if len(runtime.toolGroups) > 0 {
		toolCount = 2 * len(runtime.toolGroups)
	}
	fmt.Fprintf(os.Stderr, "mcp-openapi-proxy: registered %d tools for %d apps and %d indexed endpoints from %s\n", toolCount, len(runtime.apps), endpointCount, configPath)

	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil {
		log.Printf("MCP server error: %v", err)
		return err
	}
	return nil
}

func loadMultiAppRuntime(configPath string, extraHeaders map[string]string, maxBodyBytes int64) (*multiAppRuntime, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read MCP_APPS_CONFIG: %w", err)
	}
	var cfg AppsConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse MCP_APPS_CONFIG: %w", err)
	}
	if len(cfg.Apps) == 0 {
		return nil, fmt.Errorf("MCP_APPS_CONFIG must contain at least one app")
	}

	baseDir := filepath.Dir(configPath)
	runtime := &multiAppRuntime{apps: make(map[string]*appRuntime, len(cfg.Apps))}
	for rawName, def := range cfg.Apps {
		name := strings.TrimSpace(rawName)
		if name == "" {
			return nil, fmt.Errorf("MCP_APPS_CONFIG contains an empty app name")
		}
		if name != rawName {
			return nil, fmt.Errorf("app name %q must not have surrounding whitespace", rawName)
		}
		if strings.TrimSpace(def.Spec) == "" {
			return nil, fmt.Errorf("app %q: spec is required", name)
		}
		if def.BaseURL != "" && def.BaseURLEnv != "" {
			return nil, fmt.Errorf("app %q: base_url and base_url_env are mutually exclusive", name)
		}

		specSource := def.Spec
		if !isRemoteSpecSource(specSource) && !filepath.IsAbs(specSource) {
			specSource = filepath.Join(baseDir, specSource)
		}
		endpoints, _, err := spec.LoadSpec(specSource, !def.SkipSpecValidation)
		if err != nil {
			return nil, fmt.Errorf("app %q: load spec: %w", name, err)
		}

		baseURL := strings.TrimRight(strings.TrimSpace(def.BaseURL), "/")
		if def.BaseURLEnv != "" {
			baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv(def.BaseURLEnv)), "/")
			if baseURL == "" {
				return nil, fmt.Errorf("app %q: configured base URL environment variable is empty", name)
			}
		}

		credentialRefs := make(map[string]auth.CredentialEnvRefs, len(def.Credentials))
		for scheme, ref := range def.Credentials {
			if strings.TrimSpace(scheme) == "" {
				return nil, fmt.Errorf("app %q: credential scheme name cannot be empty", name)
			}
			credentialRefs[scheme] = auth.CredentialEnvRefs{
				KeyEnv:      strings.TrimSpace(ref.KeyEnv),
				TokenEnv:    strings.TrimSpace(ref.TokenEnv),
				UsernameEnv: strings.TrimSpace(ref.UsernameEnv),
				PasswordEnv: strings.TrimSpace(ref.PasswordEnv),
			}
		}

		appCfg := Config{
			SpecSource:         specSource,
			BaseURL:            baseURL,
			ToolPrefix:         name,
			ExcludeDeprecated:  def.ExcludeDeprecated,
			AllowInsecureHTTP:  def.AllowInsecureHTTP,
			MaxBodyBytes:       maxBodyBytes,
			AuthProfile:        name,
			SkipSpecValidation: def.SkipSpecValidation,
		}
		app := &appRuntime{
			name:         name,
			catalog:      newEndpointCatalog(endpoints, name, def.ExcludeDeprecated),
			specSource:   specSource,
			liveSpecURL:  strings.TrimSpace(def.LiveSpecURL),
			cfg:          appCfg,
			httpClient:   client.New(extraHeaders, maxBodyBytes),
			authResolver: auth.NewResolverWithCredentialEnv(name, credentialRefs),
		}
		app.defaultSecurity = selectDefaultSecurity(endpoints)
		runtime.apps[name] = app
	}
	for name, def := range cfg.ToolGroups {
		if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(name) {
			return nil, fmt.Errorf("invalid tool group name %q", name)
		}
		if _, ok := runtime.apps[def.App]; !ok {
			return nil, fmt.Errorf("tool group %q: unknown app %q", name, def.App)
		}
		if len(def.PathPrefixes)+len(def.ExactPaths) == 0 {
			return nil, fmt.Errorf("tool group %q requires at least one path selector", name)
		}
		if _, ok := nativeCatalogProviders[name]; def.NativeByDefault && !ok {
			return nil, fmt.Errorf("tool group %q has no native catalog", name)
		}
		g := &toolGroup{name: name, app: def.App, exactPaths: make(map[string]bool), nativeByDefault: def.NativeByDefault}
		for _, prefix := range def.PathPrefixes {
			if err := validateRawPath(prefix); err != nil || !strings.HasSuffix(prefix, "/") {
				return nil, fmt.Errorf("tool group %q: invalid path prefix %q", name, prefix)
			}
			g.pathPrefixes = append(g.pathPrefixes, prefix)
		}
		for _, path := range def.ExactPaths {
			if err := validateRawPath(path); err != nil {
				return nil, fmt.Errorf("tool group %q: invalid exact path %q: %w", name, path, err)
			}
			g.exactPaths[path] = true
		}
		if runtime.toolGroups == nil {
			runtime.toolGroups = make(map[string]*toolGroup)
		}
		runtime.toolGroups[name] = g
	}
	return runtime, nil
}

func isRemoteSpecSource(source string) bool {
	s := strings.ToLower(strings.TrimSpace(source))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// GenerateMultiAppTools registers exactly two tools regardless of app count.
func GenerateMultiAppTools(srv *mcp.Server, runtime *multiAppRuntime) {
	if len(runtime.toolGroups) > 0 {
		names := make([]string, 0, len(runtime.toolGroups))
		for name := range runtime.toolGroups {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			group := runtime.toolGroups[name]
			list := buildMultiDiscoverTool()
			list.Name = name + "_list"
			list.Description = "List and describe only " + name + " API operations; supports filtering and pagination."
			if group.nativeByDefault {
				list.Description = "List the " + name + " native API catalog by default. Set native=false to list callable facade operations, or pass operation to describe one."
			}
			list.InputSchema = buildGroupDiscoverInputSchema()
			call := buildMultiCallTool()
			call.Name = name + "_execute"
			call.Description = "Execute only " + name + " API operations, using existing server-side authentication. Mutations follow the original backend approval and dry-run rules."
			call.InputSchema = buildGroupCallInputSchema()
			srv.AddTool(list, buildScopedDiscoverHandler(runtime, group))
			srv.AddTool(call, buildScopedCallHandler(runtime, group))
		}
		return
	}
	srv.AddTool(buildMultiDiscoverTool(), buildMultiDiscoverHandler(runtime))
	srv.AddTool(buildMultiCallTool(), buildMultiCallHandler(runtime))
}

func buildMultiDiscoverTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        multiDiscoverToolName,
		Description: "List every endpoint in configured app OpenAPI catalogs, with pagination and full contracts. Catalogs remain static during normal use; refresh=true explicitly reloads the configured live spec or local snapshot after an application upgrade. Report spec source/freshness. Unknown/new API paths can be invoked through container_api_call using method+request_path.",
		InputSchema: buildMultiDiscoverInputSchema(),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}
}

func buildMultiCallTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        multiCallToolName,
		Description: "Execute a documented operation OR any new/undocumented HTTP endpoint by method+request_path under the configured app base URL, using existing per-app credentials. No endpoint allowlist; query, headers, cookies, content_type and body supported.",
		InputSchema: buildMultiCallInputSchema(),
	}
}

func buildMultiDiscoverInputSchema() *jsonschema.Schema {
	return mapToJSONSchema(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"app":         map[string]any{"type": "string"},
			"operation":   map[string]any{"type": "string"},
			"toolName":    map[string]any{"type": "string"},
			"q":           map[string]any{"type": "string"},
			"tag":         map[string]any{"type": "string"},
			"path_prefix": map[string]any{"type": "string"},
			"method":      map[string]any{"type": "string"},
			"auth":        map[string]any{"type": "string"},
			"deprecated":  map[string]any{"type": "boolean"},
			"cursor":      map[string]any{"type": "string"},
			"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": maxEndpointListLimit},
			"refresh":     map[string]any{"type": "boolean"},
		},
		"additionalProperties": false,
	})
}

func buildMultiCallInputSchema() *jsonschema.Schema {
	return mapToJSONSchema(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"app":          map[string]any{"type": "string"},
			"operation":    map[string]any{"type": "string"},
			"toolName":     map[string]any{"type": "string"},
			"method":       map[string]any{"type": "string"},
			"request_path": map[string]any{"type": "string"},
			"content_type": map[string]any{"type": "string"},
			"path":         genericArgumentSectionSchema(),
			"query":        genericArgumentSectionSchema(),
			"headers":      genericArgumentSectionSchema(),
			"cookies":      genericArgumentSectionSchema(),
			"body":         genericArgumentSectionSchema(),
		},
		"required":             []string{"app"},
		"additionalProperties": false,
	})
}

func buildGroupDiscoverInputSchema() *jsonschema.Schema {
	schema := buildMultiDiscoverInputSchema()
	delete(schema.Properties, "app")
	schema.Properties["native"] = mapToJSONSchema(map[string]any{
		"type":        "boolean",
		"description": "True selects the provider source catalog. False selects indexed OpenAPI facade operations. Without this argument the tool uses its configured default.",
	})
	return schema
}

func buildGroupCallInputSchema() *jsonschema.Schema {
	schema := buildMultiCallInputSchema()
	delete(schema.Properties, "app")
	schema.Required = nil
	return schema
}

func buildMultiDiscoverHandler(runtime *multiAppRuntime) mcp.ToolHandler {
	return buildScopedDiscoverHandler(runtime, nil)
}

func buildScopedDiscoverHandler(runtime *multiAppRuntime, group *toolGroup) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArguments(req)
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		appName, err := optionalStringArg(args, "app")
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		if group != nil {
			appName = group.app
		}
		operation, err := multiOperationArg(args)
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		refresh, err := optionalBoolArg(args, "refresh")
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		if appName == "" {
			if refresh != nil && *refresh {
				return errorResult("invalid_arguments", "app is required to force refresh", nil), nil
			}
			if operation != "" {
				return errorResult("invalid_arguments", "app is required when operation is provided", nil), nil
			}
			names := make([]string, 0, len(runtime.apps))
			for name := range runtime.apps {
				names = append(names, name)
			}
			sort.Strings(names)
			items := make([]any, 0, len(names))
			for _, name := range names {
				items = append(items, map[string]any{
					"app":                       name,
					"endpointCount":             runtime.apps[name].snapshot().count(),
					"source":                    runtime.apps[name].sourceKind(),
					"supportsUndocumentedPaths": true,
				})
			}
			return toolResult(map[string]any{"apps": items}, false), nil
		}

		app, ok := runtime.apps[appName]
		if !ok {
			return errorResult("unknown_app", fmt.Sprintf("app %q is not configured", appName), nil), nil
		}
		refreshError := ""
		if refresh != nil && *refresh {
			refreshError = app.refreshCatalog(true)
		}
		catalog := app.snapshot()
		if group != nil {
			native, err := optionalBoolArg(args, "native")
			if err != nil {
				return errorResult("invalid_arguments", err.Error(), nil), nil
			}
			listNative := native != nil && *native
			if native == nil && operation == "" {
				listNative = group.nativeByDefault
			}
			if listNative && group.name != "tailscale" {
				if operation != "" {
					return errorResult("invalid_arguments", "native catalog describes paths, not HNC operation IDs; omit operation", nil), nil
				}
				return app.listNativeCatalog(ctx, group, args)
			}
		}
		if operation != "" {
			entry, ok := catalog.byToolName[operation]
			if !ok || !group.allows(entry.Endpoint.Path) {
				return errorResult("unknown_operation", fmt.Sprintf("operation %q is not indexed for app %q", operation, appName), nil), nil
			}
			payload := describeEndpointPayload(entry, app.cfg)
			payload["app"] = appName
			payload["source"] = app.sourceKind()
			return toolResult(payload, false), nil
		}

		filter, err := parseEndpointListFilter(args)
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		filtered := filterEndpointEntries(catalog.entries, filter)
		if group != nil {
			scoped := make([]endpointEntry, 0, len(filtered))
			for _, entry := range filtered {
				if group.allows(entry.Endpoint.Path) {
					scoped = append(scoped, entry)
				}
			}
			filtered = scoped
		}
		start, err := decodeListCursor(filter.Cursor)
		if err != nil {
			return errorResult("invalid_cursor", err.Error(), nil), nil
		}
		if start < 0 || start > len(filtered) {
			return errorResult("invalid_cursor", "cursor is out of range", map[string]any{"cursor": filter.Cursor}), nil
		}
		end := start + filter.Limit
		if end > len(filtered) {
			end = len(filtered)
		}
		nextCursor := ""
		if end < len(filtered) {
			nextCursor = encodeListCursor(end)
		}
		items := make([]any, 0, end-start)
		for _, entry := range filtered[start:end] {
			items = append(items, map[string]any{
				"operation":    entry.ToolName,
				"method":       entry.Endpoint.Method,
				"path":         entry.Endpoint.Path,
				"description":  entry.Description,
				"requiredAuth": entry.RequiredAuth,
				"tags":         cloneStrings(entry.Endpoint.Tags),
				"deprecated":   entry.Endpoint.Deprecated,
			})
		}
		return toolResult(map[string]any{
			"app":                       appName,
			"items":                     items,
			"nextCursor":                nextCursor,
			"source":                    app.sourceKind(),
			"refreshError":              refreshError,
			"supportsUndocumentedPaths": true,
		}, false), nil
	}
}

// listNativeCatalog calls HNC's existing authenticated native catalog.
// The catalog is authoritative discovery metadata; an unwrapped native path
// must never be mislabeled executable.
func (app *appRuntime) listNativeCatalog(ctx context.Context, group *toolGroup, args map[string]any) (*mcp.CallToolResult, error) {
	provider, ok := nativeCatalogProviders[group.name]
	if !ok {
		return errorResult("unsupported_native_catalog", "this group already uses OpenAPI discovery", nil), nil
	}
	filter, err := parseEndpointListFilter(args)
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	result, err := app.callRawPath(ctx, "/v1/native-endpoints", map[string]any{
		"method": "GET", "query": map[string]any{"provider": provider},
	})
	if err != nil {
		return result, err
	}
	if result.IsError {
		return result, nil
	}
	envelope, ok := result.StructuredContent.(map[string]any)
	if !ok {
		return errorResult("invalid_catalog", "invalid native catalog envelope", nil), nil
	}
	body, ok := envelope["body"].(map[string]any)
	if !ok {
		return errorResult("invalid_catalog", "invalid native catalog body", nil), nil
	}
	rawEntries, ok := body["endpoints"].([]any)
	if !ok {
		return errorResult("invalid_catalog", "native catalog returned no entries", nil), nil
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	indexed := make(map[string]string)
	for _, entry := range app.snapshot().entries {
		if group.allows(entry.Endpoint.Path) {
			indexed[entry.Endpoint.Method+" "+entry.Endpoint.Path] = entry.ToolName
		}
	}
	items := make([]any, 0, len(rawEntries))
	for _, raw := range rawEntries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		path, ok := entry["path"].(string)
		if !ok {
			continue
		}
		evidence, _ := entry["router_evidence"].(map[string]any)
		resolved, _ := evidence["resolved_path"].(string)
		if filter.PathPrefix != "" && !strings.HasPrefix(path, filter.PathPrefix) && !strings.HasPrefix(resolved, filter.PathPrefix) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(path), query) && !strings.Contains(strings.ToLower(resolved), query) {
			continue
		}
		methods, _ := entry["methods"].([]any)
		if filter.Method != "" && !(filter.Method == "UNKNOWN" && len(methods) == 0) {
			found := false
			for _, m := range methods {
				if m == filter.Method {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		facade, _ := entry["facade_rest"].([]any)
		mode := "catalog_only"
		if len(facade) > 0 {
			mode = "facade"
		}
		callable := make([]string, 0)
		for _, mapping := range facade {
			if route, ok := mapping.(string); ok && indexed[route] != "" {
				callable = append(callable, indexed[route])
			}
		}
		item := map[string]any{
			"path": path, "methods": methods, "verification": entry["verification"],
			"facade_operations": facade, "execution": mode, "source_kind": entry["source_kind"],
			"indexed_facade_operations": callable,
		}
		for _, key := range []string{"router_evidence", "source_refs", "notes"} {
			if value, ok := entry[key]; ok && value != nil {
				item[key] = value
			}
		}
		items = append(items, item)
	}
	start, err := decodeListCursor(filter.Cursor)
	if err != nil {
		return errorResult("invalid_cursor", err.Error(), nil), nil
	}
	if start < 0 || start > len(items) {
		return errorResult("invalid_cursor", "cursor is out of range", nil), nil
	}
	end := start + filter.Limit
	if end > len(items) {
		end = len(items)
	}
	cursor := ""
	if end < len(items) {
		cursor = encodeListCursor(end)
	}
	version := ""
	if providers, ok := body["providers"].(map[string]any); ok {
		if meta, ok := providers[provider].(map[string]any); ok {
			version, _ = meta["version"].(string)
		}
	}
	return toolResult(map[string]any{
		"provider": provider, "version": version, "items": items[start:end],
		"total": len(items), "nextCursor": cursor, "source": "native_source_catalog",
		"catalog_version": body["catalog_version"],
		"notice":          "Catalog presence does not authorize native execution. Use indexed_facade_operations with the corresponding execute tool.",
	}, false), nil
}

func buildMultiCallHandler(runtime *multiAppRuntime) mcp.ToolHandler {
	return buildScopedCallHandler(runtime, nil)
}

func buildScopedCallHandler(runtime *multiAppRuntime, group *toolGroup) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArguments(req)
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		appName := ""
		var errApp error
		if group == nil {
			appName, errApp = requiredStringArg(args, "app")
		} else {
			appName = group.app
		}
		err = errApp
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		operation, err := multiOperationArg(args)
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		app, ok := runtime.apps[appName]
		if !ok {
			return errorResult("unknown_app", fmt.Sprintf("app %q is not configured", appName), nil), nil
		}
		path, err := optionalStringArg(args, "request_path")
		if err != nil {
			return errorResult("invalid_arguments", err.Error(), nil), nil
		}
		if path != "" {
			if operation != "" {
				return errorResult("invalid_arguments", "use either operation or method+request_path", nil), nil
			}
			if group != nil && !group.allows(path) {
				return errorResult("out_of_scope", "request_path belongs to a different service", nil), nil
			}
			return app.callRawPath(ctx, path, args)
		}
		if operation == "" {
			return errorResult("invalid_arguments", "operation or method+request_path is required", nil), nil
		}
		entry, ok := app.snapshot().byToolName[operation]
		if !ok || !group.allows(entry.Endpoint.Path) {
			return errorResult("unknown_operation", fmt.Sprintf("operation %q is not documented for app %q; use method+request_path to call a new/undocumented endpoint", operation, appName), nil), nil
		}
		return callEndpointArgs(ctx, entry.Endpoint, app.httpClient, app.authResolver, app.cfg, args)
	}
}

func multiOperationArg(args map[string]any) (string, error) {
	operation, err := optionalStringArg(args, "operation")
	if err != nil {
		return "", err
	}
	legacy, err := optionalStringArg(args, "toolName")
	if err != nil {
		return "", err
	}
	if operation != "" && legacy != "" && operation != legacy {
		return "", fmt.Errorf("operation and toolName disagree")
	}
	if operation != "" {
		return operation, nil
	}
	return legacy, nil
}
