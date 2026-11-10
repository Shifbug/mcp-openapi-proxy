package server

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rendis/mcp-openapi-proxy/pkg/spec"
)

// selectDefaultSecurity chooses a documented authenticated operation's
// security alternatives for the raw-path compatibility route. This retains the
// application's existing server-side credential resolution, not a client key.
func selectDefaultSecurity(endpoints []spec.Endpoint) []spec.SecurityRequirement {
	for _, ep := range endpoints {
		if len(ep.SecurityRequirements) == 0 {
			continue
		}
		hasSchemes := false
		for _, req := range ep.SecurityRequirements {
			if len(req.Schemes) > 0 {
				hasSchemes = true
				break
			}
		}
		if hasSchemes {
			return ep.SecurityRequirements
		}
	}
	return nil
}

func (app *appRuntime) snapshot() *endpointCatalog {
	app.catalogMu.RLock()
	defer app.catalogMu.RUnlock()
	return app.catalog
}

func (app *appRuntime) sourceKind() string {
	app.catalogMu.RLock()
	defer app.catalogMu.RUnlock()
	if app.liveSpecURL == "" || !app.refreshAttempted {
		return "local_snapshot"
	}
	if !app.liveActive {
		return "local_snapshot_fallback"
	}
	return "live_openapi"
}

// Refresh only from a configured live specification. The full previous catalog
// remains usable if a service is down or publishes invalid/empty metadata.
func (app *appRuntime) refreshCatalog(force bool) string {
	// Normal discovery and calls use the versioned static snapshot. A
	// refresh is only performed by an explicit upgrade-audit request.
	if !force || (app.specSource == "" && app.liveSpecURL == "") {
		return ""
	}
	app.refreshMu.Lock()
	defer app.refreshMu.Unlock()
	app.catalogMu.Lock()
	app.refreshAttempted = true
	app.catalogMu.Unlock()
	source := app.specSource
	if app.liveSpecURL != "" {
		source = app.liveSpecURL
	}
	endpoints, _, err := spec.LoadSpec(source, !app.cfg.SkipSpecValidation)
	if err != nil {
		log.Printf("app %s: OpenAPI refresh failed; using last good catalog: %v", app.name, err)
		return err.Error()
	}
	if len(endpoints) == 0 {
		log.Printf("app %s: refusing empty live OpenAPI catalog", app.name)
		return "empty live OpenAPI catalog"
	}
	next := newEndpointCatalog(endpoints, app.name, app.cfg.ExcludeDeprecated)
	if next.count() == 0 {
		return "empty indexed live OpenAPI catalog"
	}
	app.catalogMu.Lock()
	oldCount := app.catalog.count()
	app.catalog = next
	// Some live specifications omit a document-wide auth declaration even
	// though the deployment still requires its configured API key. Keep the
	// last known security defaults rather than silently dropping credentials.
	if security := selectDefaultSecurity(endpoints); len(security) > 0 {
		app.defaultSecurity = security
	}
	app.liveActive = app.liveSpecURL != ""
	app.catalogMu.Unlock()
	if oldCount != next.count() {
		log.Printf("app %s: OpenAPI catalog updated %d -> %d operations", app.name, oldCount, next.count())
	}
	return ""
}

// validateRawPath keeps broad HTTP method/path flexibility without turning
// per-app credentials into an open proxy to arbitrary hosts or URL schemes.
func validateRawPath(path string) error {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return fmt.Errorf("request_path must be an absolute path under the configured app base URL")
	}
	if strings.ContainsAny(path, "?#\\") {
		return fmt.Errorf("request_path must not contain query/fragment/backslash; supply query separately")
	}
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return fmt.Errorf("invalid path escaping: %w", err)
	}
	if strings.HasPrefix(decoded, "//") || strings.ContainsAny(decoded, "\\\r\n\x00") {
		return fmt.Errorf("invalid path")
	}
	for _, segment := range strings.Split(decoded, "/") {
		if segment == ".." || segment == "." {
			return fmt.Errorf("dot segments are not permitted in request_path")
		}
	}
	return nil
}

func (app *appRuntime) callRawPath(ctx context.Context, path string, args map[string]any) (*mcp.CallToolResult, error) {
	method, err := requiredStringArg(args, "method")
	if err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	method = strings.ToUpper(method)
	for _, c := range method {
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
			return errorResult("invalid_arguments", "invalid HTTP method", nil), nil
		}
	}
	if err := validateRawPath(path); err != nil {
		return errorResult("invalid_arguments", err.Error(), nil), nil
	}
	if app.cfg.BaseURL == "" {
		return errorResult("base_url", "raw endpoint requires a configured app base URL", nil), nil
	}

	app.catalogMu.RLock()
	security := app.defaultSecurity
	app.catalogMu.RUnlock()
	ep := spec.Endpoint{Method: method, Path: path, SecurityRequirements: security}
	// Preserve every explicitly given query/header/cookie/path field rather
	// than restricting fields to those from an older OpenAPI schema.
	for _, key := range []string{"path", "query", "headers", "cookies"} {
		params := make([]spec.Param, 0)
		for name := range sectionMap(args, key) {
			params = append(params, spec.Param{Name: name, Style: "form", Explode: true})
		}
		sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
		switch key {
		case "path":
			for i := range params {
				params[i].Style = "simple"
			}
			ep.PathParams = params
		case "query":
			ep.QueryParams = params
		case "headers":
			for i := range params {
				params[i].Style = "simple"
			}
			ep.HeaderParams = params
		case "cookies":
			ep.CookieParams = params
		}
	}
	if value, ok := args["body"]; ok && value != nil {
		contentType, _ := args["content_type"].(string)
		if contentType == "" {
			contentType = "application/json"
		}
		ep.RequestBody = &spec.RequestBody{Content: []spec.MediaType{{ContentType: contentType}}}
	}
	return callEndpointArgs(ctx, ep, app.httpClient, app.authResolver, app.cfg, args)
}
