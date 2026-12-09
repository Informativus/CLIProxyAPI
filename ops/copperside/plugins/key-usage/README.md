# key-usage — Расход по ключам

A CPA C-ABI plugin for **client keys**, not upstream credentials. It counts usage records from installation onward. One record is one model execution, not necessarily one inbound HTTP request: retries may produce separate executions. Denied client authentication never reaches this observer. This is a token report, not monetary billing.

## Build and install

In this directory with Go 1.26 and a C compiler:

```sh
CGO_ENABLED=1 go build -buildmode=c-shared -o key-usage.dylib . # macOS
./build-linux.sh /tmp/key-usage-build                        # Linux amd64/glibc
```

Build outside the active plugin directory. Copy **only** `key-usage.so` (or `key-usage.dylib` on macOS) to the trusted plugin directory; the generated `.h` is not needed. For the production volume use `/data/plugins/key-usage.so`. Ensure the CPA service can read the library and write `/data/plugin-data`. Back up `config.yaml`, preserve other plugins and merge the following fields:

```yaml
plugins:
  enabled: true
  dir: /data/plugins
  configs:
    key-usage:
      enabled: true
      priority: 1
      state_file: /data/plugin-data/key-usage.json
      timezone: Europe/Moscow
      retention_days: 90
```

A watched **config change** reapplies the directory and plugin configuration; changing `plugins.dir` does not require restarting CPA (`sdk/cliproxy/service_config.go`, `service_plugins.go`, `internal/pluginhost/config.go`). Changing the directory changes discovery for **all** plugins: preserve every existing library before changing it. Prefer an absolute path; the default `plugins` is relative to the process working directory. Do not overwrite a mapped shared library in place. Disable the plugin before a library replacement and re-enable after atomic installation.

## Reading the report

In the management panel select **Расход по ключам** in the plugin pages section, then enter the **management** key. The panel loads a public GET-only iframe and does not forward the key. Its HTML shell has no private data. Both reading and editing use CPA's management middleware; use HTTPS outside loopback. The shell keeps the key only in tab-scoped `sessionStorage` (`key-usage.mgmt`). **Выйти**, a 401/403 or closing the tab clears access. Treat all code on the management origin as trusted.

- Public shell: `/v0/resource/plugins/key-usage/page`.
- Authenticated `GET /v0/management/plugins/key-usage/report?format=json&period=7`; periods: `today`, `7`, `30`, `all`. Add `&key=<fingerprint>` for model/day totals. Without `format=json` the response is an HTML fragment.
- Authenticated `POST /v0/management/plugins/key-usage/name` accepts `{"id":"<fingerprint>","name":"Мой агент"}`. An empty name clears the label. Never use secrets as display names. Supply credentials in `Authorization: Bearer …`, not the query string.

Keys are identified by the first 12 hexadecimal digits of SHA-256. Only the last four characters of keys at least 12 characters long are shown; shorter keys show `…`. Records with no key are grouped separately by access provider. Click the mask to inspect the model alias (or model name) and calendar-day breakdown. Last seen is per key, across periods. Shares use **total tokens in the selected period**, zero when the denominator is zero. Failed count is not a success percentage.

Input, Cached, Output, Reasoning and Total are the host's `UsageDetail` counters as reported. For OpenAI-style usage cached tokens are **already part of prompt/input**, and reasoning can be part of output. Anthropic uses separate input and cache-read counters. Do not add these columns to reproduce Total: the upstream/CPA total is authoritative. See `internal/runtime/executor/helps/usage_helpers.go`, `parseOpenAIStyleUsageNode` and `parseClaudeUsageNode`.

## State and limits

Only masks, fingerprints, display names, timestamps, model labels and aggregate counters are persisted. JSON is atomically replaced from a private file (0600) on a 30-second dirty flush and on orderly plugin shutdown; an abrupt process loss may lose the current interval. Ingestion only updates an in-memory delta; disk writes and report rendering do not hold its mutex. A failed periodic write retries on the next tick. A malformed existing state file is rejected instead of overwritten. Use a distinct state file **per CPA process**; there is no cross-process locking.

Defaults: `state_file: plugin-data/key-usage.json`, `timezone: Europe/Moscow`, `retention_days: 90`. “Всё время” means all retained calendar days. Renaming a key outlives bucket expiry. Changing timezone does not rebucket old records: start a new state file if historical day boundaries must be consistent. Changing `state_file` opens that file; it does not automatically migrate history.
