package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync/atomic"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

type config struct {
	Enabled  bool `yaml:"enabled"`
	Priority int  `yaml:"priority"`
	Store    any  `yaml:"store"`
	Rules    []struct {
		Name         string   `yaml:"name"`
		CallerScopes []string `yaml:"caller_scopes"`
		APIKeys      []string `yaml:"api_keys"`
		DenyModels   []string `yaml:"deny_models"`
	} `yaml:"rules"`
}

type policy map[string][]string

var current atomic.Pointer[policy]

// Model IDs are not paths. Let '*' and '?' match provider separators too.
func normalize(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "/", "\x00")
}

func parsePolicy(raw []byte) (policy, error) {
	var cfg config
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if len(raw) != 0 && decoder.Decode(&cfg) != nil {
		// YAML errors may quote a raw key. Never send them to the host.
		return nil, errors.New("invalid client-model-guard configuration: check field names and types")
	}
	out := make(policy)
	for i, rule := range cfg.Rules {
		if len(rule.CallerScopes)+len(rule.APIKeys) == 0 || len(rule.DenyModels) == 0 {
			return nil, fmt.Errorf("rules[%d] requires caller_scopes or api_keys and deny_models", i)
		}
		for j, pattern := range rule.DenyModels {
			p := normalize(pattern)
			if _, err := path.Match(p, ""); err != nil || p == "" || strings.ContainsRune(pattern, '\x00') {
				return nil, fmt.Errorf("rules[%d].deny_models[%d]: invalid glob", i, j)
			}
			rule.DenyModels[j] = p
		}
		for j, scope := range rule.CallerScopes {
			scope = strings.ToLower(strings.TrimSpace(scope))
			if decoded, err := hex.DecodeString(scope); err != nil || len(decoded) != sha256.Size {
				return nil, fmt.Errorf("rules[%d].caller_scopes[%d]: expected 64 hex digits", i, j)
			}
			out[scope] = append(out[scope], rule.DenyModels...)
		}
		for j, key := range rule.APIKeys {
			key = strings.TrimSpace(key)
			if key == "" {
				return nil, fmt.Errorf("rules[%d].api_keys[%d]: empty key", i, j)
			}
			// Mirror sdk/cliproxy/session.CallerScope without linking the server.
			sum := sha256.Sum256([]byte("cli-proxy-api:caller-scope:v1\x00" + key))
			scope := hex.EncodeToString(sum[:])
			out[scope] = append(out[scope], rule.DenyModels...)
		}
	}
	return out, nil
}

func intercept(req *pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	active := current.Load()
	if active == nil || req.CallerScope == "" {
		return pluginapi.RequestInterceptResponse{}
	}
	patterns := (*active)[req.CallerScope]
	if len(patterns) == 0 {
		return pluginapi.RequestInterceptResponse{}
	}
	for _, model := range []string{req.RequestedModel, req.Model} {
		id := normalize(model)
		if id == "" {
			continue
		}
		for _, pattern := range patterns {
			if matched, _ := path.Match(pattern, id); !matched {
				continue
			}
			hostLog("info", "client-model-guard: blocked scope="+req.CallerScope[:8], map[string]string{"model": model})
			body, _ := json.Marshal(map[string]map[string]string{"error": {
				"message": "model " + model + " is not allowed for this API key",
				"type":    "permission_error", "code": "model_not_allowed",
			}})
			return pluginapi.RequestInterceptResponse{
				Terminate: true, StatusCode: http.StatusForbidden,
				ResponseHeaders: http.Header{"Content-Type": {"application/json"}}, ResponseBody: body,
			}
		}
	}
	return pluginapi.RequestInterceptResponse{}
}
