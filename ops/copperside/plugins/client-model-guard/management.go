package main

import (
	_ "embed"
	"net/http"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Only the static dashboard is public. CPA authenticates ManagementRoute requests.
const (
	managementPath = "/v0/management/plugins/client-model-guard"
	dashboardPath  = "/v0/resource/plugins/client-model-guard/dashboard"
)

//go:embed dashboard.html
var dashboard []byte

func registerManagement() pluginapi.ManagementRegistrationResponse {
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: managementPath + "/policy"},
			{Method: http.MethodPost, Path: managementPath + "/validate"},
		},
		Resources: []pluginapi.ResourceRoute{{
			Path: dashboardPath, Menu: "Доступ к моделям",
			Description: "Ограничения моделей по клиентским API-ключам",
		}},
	}
}

func handleManagement(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	headers := http.Header{
		"Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"},
		"Content-Type": {"application/json; charset=utf-8"},
	}
	respond := func(status int, value any) pluginapi.ManagementResponse {
		body, _ := json.Marshal(value)
		return pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body}
	}
	switch {
	case req.Method == http.MethodGet && req.Path == dashboardPath:
		headers.Set("Content-Type", "text/html; charset=utf-8")
		headers.Set("Referrer-Policy", "no-referrer")
		headers.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
		return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: headers, Body: dashboard}
	case req.Method == http.MethodGet && req.Path == managementPath+"/policy":
		return respond(http.StatusOK, current.Load())
	case req.Method == http.MethodPost && req.Path == managementPath+"/validate":
		// Use the very same parser as registration, without changing the active policy.
		// The result is a scope -> normalized globs map, never the input configuration.
		if json.Valid(req.Body) {
			if next, err := parsePolicy(req.Body); err == nil {
				return respond(http.StatusOK, next)
			}
		}
		return respond(http.StatusBadRequest, map[string]string{"error": "invalid_rules"})
	default:
		return respond(http.StatusNotFound, map[string]string{"error": "not_found"})
	}
}
