# client-model-guard

Deny model IDs for selected CPA client credentials. No root-module changes are needed.
The native plugin uses this checkout's `sdk/pluginabi` and `sdk/pluginapi` via a local
module replacement. The reference host is Copperside `53e95c0e9` (8.0.80-cpa.1).

## Build and install

From the repository root, build for Ubuntu 22.04 on generic x86-64:

```sh
docker buildx build --platform linux/amd64 \
  -f ops/copperside/plugins/client-model-guard/Dockerfile.linux \
  --output type=local,dest=/private/tmp/client-model-guard .
```

The build uses Go 1.26.10, CGO, `-buildmode=c-shared`, and `GOAMD64=v1`.
Compare the artifact's SHA-256 before and after transfer. In the CPA container's
persistent volume, stage it with a non-library extension in `/data/plugins/linux/amd64/`
and rename it atomically to `client-model-guard-v0.2.0.so`. Use a regular file, not a
symlink. The Linux loader parses `<id>[-v<version>].so`; the ID must match the config.
Use a new versioned filename for binary upgrades; do not overwrite a mapped library.

Back up `/data/config.yaml` with a timestamp. Merge the following into the existing
`plugins` mapping, preserving other plugins and replacing the fake scope:

```yaml
plugins:
  enabled: true
  dir: /data/plugins
  configs:
    client-model-guard:
      enabled: true
      priority: 10000
      rules:
        - name: example
          caller_scopes: ["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
          # api_keys: ["fake-client-A"]  # optional alternative or additional callers
          deny_models: ["*astra*"]
```

CPA orders interceptors by descending priority, then ascending ID. Keep 10000 above
other configured interceptors to block before they act. Save the watched config after
placing the file. No restart is required. Check the `pluginhost` load/registration
logs and verify a denied and an allowed request. To roll back, set this plugin's
`enabled: false` in the watched config. This removes enforcement.

Prefer `caller_scopes` to avoid duplicating secrets in CPA configuration. Compute one
locally with a hidden prompt (the result, not the credential, goes into the rule):

```sh
python3 -c 'import getpass, hashlib; print(hashlib.sha256(b"cli-proxy-api:caller-scope:v1\0" + getpass.getpass("Client key: ").strip().encode()).hexdigest())'
```

## Management page (0.2.0)

When upgrading from 0.1.0, keep the existing config and priority. The host chooses
one version per plugin ID. Verify the loaded version and policy after the upgrade;
keep the previous library for rollback. No panel patch or separate service is needed.

Open **Доступ к моделям** in the plugin menu of the same-origin management panel
(verified with `Informativus/cpa-management-teams` `v1.29.5-cpa.1`). As with
client-usage's trusted resource mode, sign in with **Запомнить пароль** on a trusted
browser over HTTPS or localhost. The public dashboard is static and contains no
credentials or configuration. The iframe checks the parent route, saved session and
API origin, never stores credentials itself and does not follow redirects.

- The browser reads `access/api-keys` via the authenticated v8 config API, masks
  keys and computes scopes in memory. It uses the first key for a read-only
  `/v1/models` listing (local registry on a standalone host), with preset families
  as fallback. Family buttons edit literal `*family*` rules, not overlapping globs.
- Optional client-usage names come from its authenticated report: IDs are private
  HMACs, so only unique configured native 3+3 masks are matched. Ambiguous or short
  keys have no inferred name. Retired scopes remain editable as unknown keys.
- CPA authenticates `GET /v0/management/plugins/client-model-guard/policy` and
  `POST /v0/management/plugins/client-model-guard/validate`. Both return normalized
  scope-to-pattern maps; validation uses the registration parser without applying
  changes. Saving converts legacy `api_keys` to scopes and replaces **only** the
  rules array via `PUT /v8/management/config/plugins/configs/client-model-guard/rules`
  with `If-Match` from the plugin config GET. A changed file produces HTTP 412;
  retry reloads the file and keeps the draft, requiring review if that same scope
  changed. Success is shown only after the active policy matches the validated one.

## Behavior and limits

- Rules are additive. A nonempty rule needs at least one 64-hex scope or nonblank
  client key, and one nonblank deny glob. Raw keys become scopes at load time.
  Unknown fields, malformed rules and invalid glob syntax are rejected without
  logging input values. On initial failure the guard is not active; check host
  errors before relying on it. On invalid reconfiguration of the same instance,
  the guard logs an error and keeps its last valid policy. Removing the rules or
  setting `rules: []` clears it. Missing caller scope always passes through.
- Case-insensitive whole-ID globs use Go `path.Match` syntax (`*`, `?`, classes,
  escapes), treating `/` as ordinary data. `*astra*` matches both provider-prefixed
  and reasoning-suffixed names such as `codex/GPT-6-ASTRA(high)`.
- The before-auth hook sees the authenticated client's `RequestedModel` and current
  `Model` before upstream credential selection. A match terminates with HTTP 403,
  JSON `permission_error` / `model_not_allowed`, and an info log containing the
  first eight scope digits and matched model. After a Responses WebSocket upgrade,
  CPA closes the connection without an error frame for this 403; the denied request
  still does not reach upstream (`openai_responses_websocket_forward.go:454`).
  Unroutable requests may fail earlier. This is a name policy:
  aliases or rewrites that only reveal a denied name **after** the hook must also
  be denied by their visible IDs.
- CPA routes chat, Responses (HTTP, WebSocket and compact, including Codex aliases),
  Claude messages, and Gemini generation, counting and interactions through the
  shared execution hooks. **Exception:** `POST /backend-api/codex/alpha/search`
  selects credentials directly in `internal/api/server_routes.go` and is not guarded.
  Model listings are unchanged; a separate `model_list` response interceptor could
  filter them using caller-scope metadata.
