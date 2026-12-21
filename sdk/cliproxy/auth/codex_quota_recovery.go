package auth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	log "github.com/sirupsen/logrus"
)

// Probe serially and delay the next sweep until five minutes after the last
// request. Even slow probes cannot overlap or cause catch-up bursts.
func (m *Manager) runCodexQuotaRecovery(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
		now := time.Now()
		var ids []string
		m.mu.RLock()
		for id, auth := range m.auths {
			if m.codexQuotaRecoveryCandidate(auth, now) {
				ids = append(ids, id)
			}
		}
		m.mu.RUnlock()
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			auth, ok := m.GetByID(id)
			if !ok || !m.codexQuotaRecoveryCandidate(auth, time.Now()) || !m.codexQuotaUsable(ctx, auth) {
				continue
			}
			if reset, models, err := m.resetQuota(ctx, id, auth); err == nil && reset != nil {
				log.Infof("codex quota recovered early: auth=%s models=%d", reset.FileName, len(models))
			}
		}
	}
}

func (m *Manager) codexQuotaRecoveryCandidate(auth *Auth, now time.Time) bool {
	if auth == nil || !strings.EqualFold(auth.Provider, "codex") || auth.Disabled || auth.Status == StatusDisabled ||
		m.cooldownDisabledForAuth(auth) || hasUnauthorizedAuthFailure(auth) || auth.Attributes["api_key"] != "" {
		return false
	}
	if authMetadataString(auth, "access_token") == "" || authMetadataString(auth, "account_id") == "" {
		return false
	}
	// ResetQuota clears all scopes. Do not remove an unrelated live block.
	longQuota := false
	eligible := func(q QuotaState, retry, nonQuota time.Time) bool {
		if nonQuota.After(now) {
			return false
		}
		if !q.Exceeded || (q.Reason != "quota" && q.Reason != "credential_quota") {
			return !retry.After(now) && !q.NextRecoverAt.After(now)
		}
		if q.NextRecoverAt.Sub(now) > 10*time.Minute {
			longQuota = true
		}
		return true
	}
	if !eligible(auth.Quota, auth.NextRetryAfter, auth.nonQuotaCooldownUntil) {
		return false
	}
	for _, state := range auth.ModelStates {
		if state == nil {
			continue
		}
		if !eligible(state.Quota, state.NextRetryAfter, state.nonQuotaCooldownUntil) {
			return false
		}
		if shadow := state.credentialQuotaShadow; shadow != nil && !eligible(shadow.Quota, shadow.NextRetryAfter, shadow.nonQuotaCooldownUntil) {
			return false
		}
	}
	return longQuota
}

func (m *Manager) codexQuotaUsable(parent context.Context, auth *Auth) bool {
	// Usage belongs to the original ChatGPT OAuth account, not the SIWC partition.
	ctx, cancel := context.WithTimeout(WithCodexClientRequest(parent, true), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com/backend-api/wham/usage", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Chatgpt-Account-Id", authMetadataString(auth, "account_id"))
	resp, err := m.HttpRequest(ctx, auth, req)
	if err != nil || resp == nil || resp.Body == nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	const maxSize = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	var usage map[string]any
	if err != nil || len(body) > maxSize || json.Unmarshal(body, &usage) != nil || ctx.Err() != nil {
		return false
	}
	limit, _ := usage["rate_limit"].(map[string]any)
	return limit != nil && codexLimitsAvailable(usage)
}

// A model-specific or code-review limit may veto account-wide recovery.
func codexLimitsAvailable(value any) bool {
	switch obj := value.(type) {
	case map[string]any:
		for key, child := range obj {
			switch {
			case key == "error" && child != nil, key == "allowed" && child != true, key == "limit_reached" && child != false:
				return false
			case key == "rate_limit_reached_type" && child != nil:
				return false
			case key == "spend_control" && child != nil:
				control, _ := child.(map[string]any)
				if control["reached"] != false {
					return false
				}
			case key == "model_usage" && child != nil:
				models, ok := child.(map[string]any)
				if !ok {
					return false
				}
				for _, model := range models {
					usage, _ := model.(map[string]any)
					available, ok := usage["available"].(bool)
					if !ok || (!available && usage["available_at"] != nil) {
						return false
					}
				}
			case key == "additional_rate_limits" && child != nil:
				limits, ok := child.([]any)
				if !ok {
					return false
				}
				for _, item := range limits {
					entry, _ := item.(map[string]any)
					if entry["rate_limit"] == nil {
						return false
					}
				}
			case key == "rate_limit" || (child != nil && strings.HasSuffix(key, "_rate_limit")):
				limit, _ := child.(map[string]any)
				if limit["allowed"] != true || limit["limit_reached"] != false || limit["primary_window"] == nil {
					return false
				}
			case key == "primary_window" || (key == "secondary_window" && child != nil):
				window, _ := child.(map[string]any)
				used, ok := window["used_percent"].(float64)
				if !ok || used < 0 || used >= 100 {
					return false
				}
			}
			if !codexLimitsAvailable(child) {
				return false
			}
		}
	case []any:
		for _, item := range obj {
			if !codexLimitsAvailable(item) {
				return false
			}
		}
	}
	return true
}
