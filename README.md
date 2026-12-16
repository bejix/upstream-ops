# UpstreamOps

[English](README.md) | [简体中文](README.zh.md)

> UpstreamOps is a centralized monitoring and operations dashboard for NewAPI and Sub2API upstream sites. It helps manage upstream accounts, balances, spending, model or group rates, rate changes, upstream API keys, recharge and redeem workflows, subscriptions, announcements, and notification alerts.

It also includes an OpenAI / Claude / Responses / Gemini compatible request gateway: create gateway API keys, bind monitored channels or direct providers, schedule by rate and weight, convert protocols, fail over on errors, and record per-request usage and cost estimates.

> This project is based on [worryzyy/upstream-hub](https://github.com/worryzyy/upstream-hub). Thanks to [@worryzyy](https://github.com/worryzyy) for the original open-source work.

## Sponsor

<details open>
<summary>Click to expand</summary>

<table>
<tr>
<td width="180"><a href="https://cmzi.com/aff/CHTVTQWE"><img src="https://zhenxiansheng-1251032746.file.myqcloud.com/Markdown/2020/12/29/zi-yuan-32.png" alt="cmzi.com" width="150"></a></td>
<td>Thanks to 触摸云 for sponsoring this project. 触摸云 provides overseas cloud computing services, including Hong Kong cloud servers, US high-defense servers, physical servers, protection services, acceleration CDN, and self-developed CDN systems. UpstreamOps users can use <a href="https://cmzi.com/aff/CHTVTQWE">this link</a>.</td>
</tr>
</table>

</details>

## Why Use UpstreamOps

When you maintain multiple NewAPI or Sub2API upstream accounts, balance, spending, rates, announcements, API keys, subscriptions, and recharge entry points are usually scattered across different admin panels. Manually logging in one by one is repetitive and can easily miss low balances, rate changes, login failures, expiring subscriptions, or upstream announcements.

UpstreamOps focuses on these problems:

- Centralized status view: balances, spending, rates, announcements, subscriptions, and abnormal states across multiple upstreams.
- Less manual checking: scheduled balance, spending, rate, and subscription usage synchronization.
- Faster risk detection: low balances, rate changes, login failures, monitor failures, low subscription quota, and expiring subscriptions can be pushed through notifications.
- Historical tracking: rate changes, balance snapshots, notification logs, and upstream announcements are stored locally.
- Easier operations: API key management, recharge, redeem, subscription purchase, and renewal are available from one entry point.
- Complex network support: global proxy support with per-upstream, per-notification-channel, and per-captcha-provider proxy switches.

## Preview

![UpstreamOps preview 1](docs/images/demo1.png)

![UpstreamOps preview 2](docs/images/demo2.png)

![UpstreamOps preview 3](docs/images/demo3.png)

![UpstreamOps preview 4](docs/images/demo4.png)

![UpstreamOps preview 5](docs/images/demo5.png)

![UpstreamOps preview 6](docs/images/demo6.png)

![UpstreamOps preview 7](docs/images/demo7.png)

## Features

### Request Gateway

- Client endpoints (Bearer / `x-api-key`):
  - `GET /v1` (or `GET /` when the SPA is not mounted) for endpoints discovery
  - `GET /v1/models`, `GET /v1/usage`
  - `POST /v1/chat/completions`, `POST /v1/completions`
  - `POST /v1/responses` (OpenAI Responses, including stream / subpaths)
  - `POST /v1/messages`, `POST /v1/messages/count_tokens` (Anthropic)
  - Passthrough-style: `/v1/embeddings`, `/v1/images/*`, `/v1/videos/*`, and similar (model rewrite, path preserved)
  - `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent` (JSON array by default, SSE with `?alt=sse`), `:countTokens`; `GET /v1beta/models`, `GET /v1beta/models/{model}` (Gemini)
  - Compatibility paths: `/chat/completions`, `/responses`, Codex `/backend-api/codex/*`, Antigravity `/antigravity/v1/*` and `/antigravity/v1beta/*`, and more
- **Gateway groups** own routes, mapping, model lists, and retry/failover policy; multiple keys per group share the same config.
- **Two route sources**:
  - **Monitored channel**: NewAPI / Sub2API channel + source group; “ensure upstream keys” creates/reuses dedicated source API keys.
  - **Direct provider**: base URL, API key, default billing rate, auth style, and proxy toggle managed inside the gateway (no monitor channel required).
- **Route key binding**: “ensure upstream keys” binds each route to its own key and never modifies existing upstream keys (no renaming, regrouping, or quota/expiry reset); changing a route's source group clears the old binding. Channels are processed in parallel, and keys within the same channel are bound one at a time. If a bound key is deleted or expires upstream, use **Rebind key** on the route row to pick an existing key from that channel.
- Scheduling: source-group rate conversion (raw / ×100 / ÷100 / custom) plus weight; group sort direction; optional re-sort after rate scans.
- Visual model mapping (A→B, `*` wildcard) and model list (pull from upstream with dedupe / custom / auto·manual·hybrid); preview, sync, and probe per route.
- **Protocol conversion** (JSON and incremental SSE):
  - OpenAI Chat ↔ Anthropic Messages
  - OpenAI Chat ↔ OpenAI Responses
  - Anthropic ↔ OpenAI Responses
  - Gemini ↔ OpenAI Chat / Anthropic / OpenAI Responses (through Chat)
  - Per-route `upstream_protocol`: `auto` / `openai` (Chat) / `openai_responses` / `anthropic` / `gemini`
  - Reasoning effort: reasoning parameters from all four protocols are normalized into one intent and written back in the target format. Level ↔ budget table: minimal 512 / low 1024 / medium 8192 / high 24576 / xhigh 32768 / max 128000.
    - To Anthropic: `thinking.budget_tokens`, at least 1024 and below `max_tokens`; `none` or a `max_tokens` too small for 1024 leaves thinking off; custom `temperature` / `top_p` are dropped when thinking is on.
    - To OpenAI: `max` becomes `xhigh`; unknown levels are not sent. From Anthropic, `output_config.effort` is read first, then the `thinking.budget_tokens` range; `thinking.adaptive` without effort maps to `high`.
    - To Gemini: the format depends on the version in the model name. gemini-2.5 gets only `thinkingConfig.thinkingBudget`, clamped per series: flash at most 24576, flash-lite 512–24576, pro 128–32768. Pro cannot turn thinking off, so `none` becomes 128. gemini-3 and later get `thinkingLevel`: Flash uses minimal / low / medium / high; other models only have low / high, so minimal becomes low and medium becomes high. Gemini 3 cannot turn thinking off, so `none` becomes the lowest level. `auto` is always `thinkingBudget=-1`. Aliases without a version (e.g. `gemini-flash-latest`) get a budget, capped at 32768. Models 2.0 and earlier do not support thinking, so `thinkingConfig` is removed. When a request from another protocol turns thinking on, `includeThoughts` is turned on too, and thought summaries come back as `reasoning_content`.
    - From Gemini: `thinkingLevel` is read first, then `thinkingBudget` (`-1` dynamic, `0` off). To OpenAI, neither `0` nor `-1` sends `reasoning_effort`. To Anthropic, the original budget is used as-is, and `0` becomes `thinking.disabled`. The reasoning level in usage logs also reads `thinkingConfig`.
  - Model-name suffix: `model(level)` or `model(budget)`, e.g. `gpt-5(high)`, `claude-sonnet-4-6(16384)`, `(none)` / `(0)` off, `(auto)` / `(-1)` dynamic. The suffix is stripped before route matching, model mapping and pricing, and overrides the reasoning fields in the body; a mapping target may carry its own suffix, which wins over the client's. Unrecognized parentheses are kept as-is. The model in a Gemini URL supports suffixes too, e.g. `/v1beta/models/gemini-2.5-flash(16384):generateContent`.
- **Gemini compatibility** (`/v1beta`; the inbound protocol is logged as `gemini`):
  - Requests: `contents` / `parts` and `systemInstruction`; in `generationConfig`, temperature / topP / maxOutputTokens / stopSequences / candidateCount / responseMimeType / responseSchema / responseJsonSchema / thinkingConfig; `tools.functionDeclarations`; `toolConfig.functionCallingConfig` (AUTO and VALIDATED map to auto, NONE to none, ANY to required, or to the named function when exactly one is allowed). Multimodal input supports `inlineData` (image / audio / file) and `fileData`; multi-turn history supports `functionCall` / `functionResponse`.
  - Responses: `candidates`, `finishReason` (STOP / MAX_TOKENS / SAFETY / OTHER), and `usageMetadata`. `promptTokenCount` includes cached tokens, and `cachedContentTokenCount` is the cached share of it; `candidatesTokenCount` excludes thinking, which is reported separately in `thoughtsTokenCount`. Cached tokens are billed once. Error bodies use `{"error":{"code","message","status"}}`.
  - Streaming: `streamGenerateContent` returns a JSON array by default, and SSE with `alt=sse`.
  - thoughtSignature: Gemini's `thoughtSignature` is carried in the Chat tool call's `extra_content.google.thought_signature` and restored on the way back, so signatures from multi-turn tool calls reach Gemini unchanged. When sending to a Gemini 3 upstream, if the first functionCall of a step in the history has no signature, the placeholder `skip_thought_signature_validator` is added.
  - `countTokens`: forwarded to the upstream `:countTokens` when a route is explicitly set to gemini; otherwise estimated locally (about 4 characters per token, 258 per image) and returned as `{"totalTokens":N}`.
  - Model list: `GET /v1beta/models` comes from the same source as `/v1/models` and is always in Gemini format. With `pageSize` it is paginated and returns `nextPageToken`; without it, all models are returned. `/v1beta/models/{model}` returns one model, or 404 if it does not exist.
  - Limitations: built-in tools such as `googleSearch` / `codeExecution`, `safetySettings`, and `cachedContent` are not passed to non-Gemini upstreams. Chat cannot reference non-image files by URI, so such `fileData` parts become a text note. When the upstream is Responses, the final streamed chunk has no `usageMetadata` (usage logs and billing still use the upstream usage).
- **Gemini upstream**: applies when a route or direct provider sets `upstream_protocol=gemini`; `auto` never picks gemini.
  - The request path depends on the model and whether the request streams: `/v1beta/models/{m}:generateContent` or `:streamGenerateContent?alt=sse`. The body does not include `model` / `stream`.
  - Authentication uses `x-goog-api-key`; a direct provider set to **Bearer only** sends `Authorization` instead.
  - Usage is parsed from `usageMetadata`.
  - EOF after a chunk with `finishReason` counts as a normal end. Each of these counts as a failure, and can fail over to another route if nothing has been sent to the client yet: disconnecting before any `finishReason`, a 200 with no data, or a 200 carrying a JSON error body.
  - Model pulls use `GET /v1beta/models`.
- Failover on network errors, 429, and 5xx with temporary pause; optional “failover on 4xx”; group-level retry count, max switches, and cooldown.
- **First-token timeout** (optional): fail fast on the first byte when another route can still be tried.
- **System prompt injection** (per group): ordered rules scoped to all keys or selected keys; injects into Chat `system`, Responses `instructions`, Anthropic `system`, and Gemini `systemInstruction` (HTTP and Responses WebSocket).
- **`service_tier` policy** (per group): match `all` / `default` / `priority` / `flex` (and normalize `fast` → `priority`); actions include passthrough, filter, force `default` / `priority`, or block.
- **Responses WebSocket**: upgrades `/v1/responses` when requested; only Responses-capable routes are eligible (protocol cannot change mid-session).
- **Responses tools bridge**: when lowering Responses→Chat/Anthropic, preserves custom tools, namespaced tools, and `tool_search` round-trips.
- **Image / video billing input**: derives request count, size tier, and duration from image/video endpoints and Responses image-generation tool usage for cost estimates.
- User-Agent modes: `passthrough` / `group` / `custom`; admin model pull and probe fall back to the default UA.
- Usage logs aligned with sub2api fields (endpoint, protocol, tokens including cache buckets, cost, latency, first-token latency, success/error detail) with list, stats, model filters, and cleanup.
- Pricing: reference prices come from [models.dev](https://models.dev) (overridable on the Prices page) and `actual_cost = base_cost × account_billing_rate` (via shared rate-conversion rules).
- Runtime knobs (hot-reloadable `gateway` section in system settings): forward timeout, models cache TTL, temp pause, batch concurrency, usage error truncation, and more.
- Admin UI: Dock **Request Gateway** (`/gateway`); management APIs under `/api/gateway/*` (admin auth required).

### Model Tests

- The `Model Tests` page (`/model-tests`) runs test cases against models through the real gateway: requests go in-process to the `/v1/*` routes with a chosen gateway key, so routing, model mapping, failover, billing, and usage logs behave exactly like client traffic. Test requests use the `User-Agent` `UpstreamOps-ModelEval/<version>`.
- A run expands **models × cases × protocols × reasoning efforts × repeats**. Protocols: OpenAI Chat, OpenAI Responses, Anthropic Messages. Efforts reuse the gateway's unified reasoning layer (`none` … `max` / `auto`; Anthropic gets a converted `thinking` budget).
- Each result records tokens, gateway and client-side duration / first-token time, TPS, cost, request id, upstream channel and model, attempts, requested effort, and the effort read back from the usage log (mismatches are flagged).
- Built-in cases `candy.v1` (the codex-candy-eval prompt, answer 21), `pelican.html.v1` (pelican-on-a-bicycle HTML, structure check followed by manual review), and `dubias.fingerprint.v1` (dubias model fingerprint) are read-only and verified by SHA-256 before every run; custom cases support regex, HTML, fingerprint, or manual-review judging.
- HTML results are shown in an isolated preview (`sandbox=""` iframe + CSP + server-side sanitizing; scripts, forms, navigation, and external resources never run). Pending results can be reviewed (pass / fail, optional 1–5 score, note); a review updates the series state and can trigger failure / recovery notifications.
- Plans support 5-field cron with time zone, per-run cost cap, a global daily budget, item caps, notification policies, and auto-disable after consecutive failures.

### Upstream Channel Management

- Supports NewAPI and Sub2API upstreams.
- Supports username/password credentials and token/cookie credentials.
- Enables or disables monitoring per channel.
- Supports custom channel sort order; higher values are displayed and monitored first.
- Configures low-balance alert thresholds.
- Tests login and manually syncs balances and rates.
- Supports extra login form parameters for modified NewAPI or Sub2API login endpoints.
- Supports Cloudflare Turnstile solving for upstream login flows.
- Opens upstream site URLs directly from channel cards.
- Supports clearing saved login information from channel cards.
- Searches channels by name, username, site URL, notes, or tags; filters by status (healthy / low balance / login failed / not yet synced / paused) or tag; sorts by name, username (Chinese by pinyin), health, or balance.
- Supports custom tags and notes per channel; tags can be used directly as filters.
- Channel cards show the login username; the channel list remembers the per-page size in the browser across reloads.
- Supports a "only show groups with created keys" toggle: when enabled, channel cards, group dialogs, rate panels, and rate-change notifications only cover groups that already have API keys; gateway forwarding and notification settings still see all groups, and local rate snapshots always keep the full set.
- Click a group on a channel card to expand its upstream models: for NewAPI, the group → model list, group ratio, and tiered pricing are parsed from the upstream `/api/pricing`; for Sub2API, the upstream Model Plaza (`/api/v1/model-plaza`, v0.1.168 and later) is used first, then Available Channels (`/api/v1/channels/available`), showing group → models, the group rate (your personal rate when set), and list prices (USD per million tokens, before the group rate). Both are opt-in Sub2API site settings; when neither is enabled a notice is shown.
- Deleting a channel cleans related snapshots, rates, announcements, notification cooldowns, and notification logs.

### Balance and Spending Monitoring

- Shows total balance, today spending, total spending, lowest-balance channel, and abnormal channel count.
- Today spending rolls over at midnight Beijing time: if a channel has no spending sample for the current day (for example, monitoring is paused), its today spending shows 0.
- Periodically collects balance and spending data.
- Displays balance history trends.
- Pushes notifications when balance falls below the configured threshold.
- Supports cooldown for repeated low-balance alerts.
- Supports recharge multiplier conversion for balance, spending, and redeem values, using either the upstream multiplier or a manual divide/multiply mode.

### Rate Monitoring

- Syncs upstream model or group rates.
- Stores current rate snapshots.
- Records rate change history.
- Supports paginated rate change history and channel filters.
- Sends rate change notifications.
- Merges multiple rate changes from the same scan into one notification.
- Merges added and removed groups in the same scan into one structure-change notification.
- Filters small rate changes by minimum percentage.
- Supports notification subscriptions filtered by upstream channel and rate group.
- Provides a full channel group overview with search and sorting by channel or rate.

### Subscription Management and Usage Monitoring

For Sub2API upstream channels, UpstreamOps provides subscription lifecycle management and usage monitoring:

- Queries upstream subscription plans and payment methods.
- Purchases or renews subscriptions.
- Supports QR code, redirect URL, and form-submit payment launch modes.
- Queries daily, weekly, and monthly quota limits, used amount, remaining amount, and remaining percentage.
- Shows subscription expiration time, remaining days, and status.
- Sends low remaining-quota alerts for daily, weekly, and monthly windows.
- Sends expiring-subscription alerts.
- Supports cooldown for repeated subscription alerts.
- Provides summary cards and detail dialogs in the frontend.

### Captcha Provider Balance Management

- Supports CapSolver, 2Captcha, AntiCaptcha, and YesCaptcha.
- Queries captcha provider account balances.
- Refreshes one provider balance manually.
- Refreshes all provider balances in batch.
- Shows balance value, balance unit, refresh time, and error message.

### Global Proxy and Upstream HTTP Settings

- Supports HTTP, HTTPS, and SOCKS5 proxies.
- Supports proxy username and password.
- Allows upstream channels, notification channels, and captcha providers to opt in separately.
- Allows version checks to use the proxy separately.
- Configures upstream request timeout and `User-Agent`.
- Provides proxy connectivity testing in the system settings page.

### Upstream Announcements

- Syncs NewAPI announcements from `/api/status` and `/api/notice`.
- Syncs Sub2API user-visible announcements from `/api/v1/announcements`.
- Announcement sync runs with rate sync and does not require a separate cron task.
- The first sync only creates a baseline and does not push historical announcements.
- New announcements are stored locally and pushed through notification channels.
- Shows recent announcements on the dashboard.
- Supports paginated announcement queries and detail views.
- Renders announcement details as Markdown.
- Cleans up related announcements when an upstream channel is deleted.
- Supports retention-based announcement cleanup.
- Supports channel-level `ignore_announcements`.

### Notification Channels

Supported notification channels:

- Telegram
- Webhook
- Email
- WeCom
- DingTalk
- Feishu
- ServerChan3

Notification channels support subscription filters:

- Empty or `[]`: receive all events.
- `mode=all`: receive all events from selected upstreams.
- `mode=groups`: receive only selected rate groups for rate-related events. Announcement, balance, login failure, and monitor failure events are still filtered by upstream channel.

### Upstream API Key Management

From each channel card, you can manage upstream API keys:

- List API keys.
- Search by name or key.
- Filter by status.
- Create API keys.
- Edit name, group, status, quota, expiration time, IP allowlist or blocklist, model restrictions, and related fields.
- Delete API keys.
- Reveal and copy full keys.
- From the group overview, create an API key directly in a selected group or move one existing key from the same channel into that group.
- Before moving a key, the target group is revalidated and a source-to-target confirmation is shown. Keys already in the target group remain visible but cannot be selected again.

Available fields depend on the upstream type and its API capability.

### Recharge and Redeem

From each channel card, you can handle upstream recharge and redeem workflows:

- Query upstream recharge configuration.
- Supports upstream-provided payment methods such as Alipay and WeChat Pay.
- Supports QR code, redirect URL, and form-submit payment launch modes.
- Prefers QR code on desktop and redirect on mobile.
- Redeems redeem codes online.
- Shows returned balance, concurrency, group subscription, validity period, and related results.
- Sub2API channels additionally support subscription purchase and renewal.

### System Settings

The system settings page manages:

- Admin login authentication.
- Admin username and password.
- Token signing secret.
- Balance sync cron.
- Rate sync cron.
- Scheduler concurrency.
- Monitor log, balance snapshot, notification log, and announcement retention.
- Model test run retention.
- Rate change notification merge policy.
- Minimum rate change percentage for notifications.
- Low-balance alert cooldown.
- Daily, weekly, and monthly subscription remaining percentage thresholds.
- Subscription expiration threshold.
- Subscription alert cooldown.
- Maximum notification retry attempts.
- Global proxy configuration.
- Proxy connectivity test.
- Version check result notification.
- Upstream request timeout and `User-Agent`.
- Request gateway runtime settings (`gateway` section: forward timeout, models cache, temp pause, batch concurrency, usage error truncation, and more).
- Notification channels.
- Captcha providers.

Saving writes the configuration file. Applying settings hot-reloads authentication, scheduler, notification policy, proxy, upstream HTTP, and gateway runtime settings. Notification channels and captcha providers take effect immediately after database writes.

## Quick Start

### Docker Compose with SQLite

SQLite is the default deployment mode.

```bash
cp .env.example .env
```

Edit `.env` and set at least:

```env
APP_SECRET=replace-with-a-random-string-at-least-32-bytes
```

`APP_SECRET` is used to encrypt sensitive fields with AES-GCM, including upstream passwords, tokens, cookies, notification channel secrets, and captcha provider API keys. If you change it later, existing encrypted data cannot be decrypted.

For public access, enable admin login:

```env
AUTH_ENABLED=true
ADMIN_USERNAME=admin
ADMIN_PASSWORD=replace-with-a-strong-password
```

Docker pulls `ghcr.io/bejix/upstream-ops:${IMAGE_TAG:-latest}` by default. Configuration and data are stored in the host `data/` directory.

Start:

```bash
docker compose up -d
```

Default URL:

```text
http://localhost:8080
```

Default database file inside the container:

```text
/app/data/upstream-ops.db
```

The host file is `data/upstream-ops.db`. Runtime system settings are persisted to `data/config.yaml`.

### Pin the Image Version

The default image tag comes from `.env`:

```env
IMAGE_TAG=latest
```

For production, pin a specific version:

```env
IMAGE_TAG=v0.0.12
```

## MySQL Deployment

Use the MySQL compose file together with the base compose file:

```bash
docker compose -f docker-compose.yml -f docker-compose.mysql.yml up -d
```

Required `.env` values:

```env
APP_SECRET=replace-with-a-random-string-at-least-32-bytes
MYSQL_DATABASE=upstreamops
MYSQL_USER=upstreamops
MYSQL_PASSWORD=replace-with-database-password
MYSQL_ROOT_PASSWORD=replace-with-root-password
MYSQL_PORT=33069
```

## Environment Variables

### Basic

```env
HTTP_PORT=8080
IMAGE_TAG=latest
SERVER_MODE=release
LOG_LEVEL=info
```

- `HTTP_PORT`: host port.
- `IMAGE_TAG`: Docker image tag.
- `SERVER_MODE`: Gin mode, usually `release`.
- `LOG_LEVEL`: log level.

### Database

SQLite:

```env
DATABASE_DRIVER=sqlite
DATABASE_PATH=/app/data/upstream-ops.db
```

MySQL:

```env
DATABASE_DRIVER=mysql
DATABASE_HOST=mysql
DATABASE_PORT=3306
DATABASE_USER=upstreamops
DATABASE_PASSWORD=change-me
DATABASE_NAME=upstreamops
```

### Security and Login

```env
APP_SECRET=please-change-me-to-a-long-random-secret-32bytes-min
AUTH_ENABLED=false
ADMIN_USERNAME=admin
ADMIN_PASSWORD=
AUTH_TOKEN_SECRET=
```

- `APP_SECRET`: required master secret.
- `AUTH_ENABLED`: enables admin login.
- `ADMIN_USERNAME`: admin username.
- `ADMIN_PASSWORD`: admin password.
- `AUTH_TOKEN_SECRET`: token signing secret. Falls back to `APP_SECRET` when empty.

## Local Development

Backend:

```bash
go run ./cmd/server
```

Default backend port:

```text
8418
```

Frontend:

```bash
cd frontend
pnpm install
pnpm dev
```

Default frontend development URL:

```text
http://127.0.0.1:3010
```

Checks:

```bash
go test ./...
```

```bash
cd frontend
pnpm lint
pnpm exec tsc --noEmit --incremental false
pnpm build
```

## Proxy and Upstream HTTP Settings

System settings can configure global proxy and upstream request settings. Proxy is disabled by default, protocol defaults to `http`, upstream timeout defaults to `30` seconds, and `User-Agent` defaults to `upstream-ops/0.1`.

Configuration fields:

```yaml
proxy:
  enabled: false
  versionCheckEnabled: false
  protocol: http
  host: 127.0.0.1
  port: 7890
  username: ""
  password: ""

upstream:
  timeoutSeconds: 30
  userAgent: upstream-ops/0.1

gateway:
  tempPauseSeconds: 30
  forwardTimeoutSeconds: 600
  modelsCacheTTLSeconds: 60
  maxFailoverSwitches: 8
  routeBatchConcurrency: 8
  usageErrorBodyBytes: 32768
  usageErrorMsgRunes: 500
  usageErrorHeaderValueRunes: 8192
  usageErrorHeadersJSONBytes: 65536
```

- `proxy.enabled`: enables global proxy.
- `proxy.versionCheckEnabled`: routes version checks through proxy.
- `proxy.protocol`: `http`, `https`, or `socks5`.
- `proxy.host` / `proxy.port`: proxy host and port.
- `proxy.username` / `proxy.password`: optional proxy authentication.
- `upstream.timeoutSeconds`: upstream request timeout.
- `upstream.userAgent`: upstream request `User-Agent` (also the default UA fallback for gateway admin model pull / probe).
- `gateway.*`: request-gateway runtime knobs (forward timeout, models cache, temp pause, batch concurrency, usage error truncation, and more); hot-reloadable from system settings.
- When `proxy.enabled=false`, per-channel `proxy_enabled` settings do not take effect.

Proxy test endpoint:

```text
POST /api/settings/proxy/test
```

## Upstream Channel Configuration

Upstream channels can enable `proxy_enabled` individually. Upstream login, balance sync, rate sync, announcement sync, API key management, recharge, redeem, and subscription APIs use proxy only when both global proxy and channel proxy are enabled.

### NewAPI

NewAPI supports two credential modes.

Username/password mode:

- Provide upstream site URL, username, and password.
- If the login endpoint requires extra fields, provide a JSON object in extra form parameters.
- If Turnstile is enabled, configure a captcha provider first, then enable Turnstile in the channel.

Newer NewAPI builds (QuantumNous/new-api and forks) issue short-lived `access_token` Bearer JWTs (default 15 minutes) at login and return a `new_api_refresh` refresh token. UpstreamOps automatically calls `/api/user/auth/refresh` to renew the access token and rotate the refresh token before it expires, so frequent re-login is not needed. Older NewAPI builds still authenticate via `Set-Cookie: session=...` plus the `New-Api-User` header; the connector auto-detects and supports both.

Login and refresh requests send `Origin` / `Referer` derived from the site URL. Only an explicit 401 (refresh token invalid) falls back to password login; other failures such as 403, 409, 429, 5xx, or network errors keep the stored session and record the error, so repeated logins cannot exhaust the upstream session limit. Session refresh and login are serialized per channel.

Token/cookie mode:

```json
{
  "cookie": "session=xxx; other=yyy",
  "user_id": "123"
}
```

NewAPI token mode also supports access tokens. Use `access_token` instead of `cookie`. Cookie and access token are mutually exclusive, but `user_id` is always required:

- Newer NewAPI (rc.41 and later): create a scoped `nap_` token under Security settings / Access tokens with `profile:read`, `api_key:read`, `api_key:write`, `api_key:reveal`, `usage:read`, `wallet:read`, `wallet:write`. A missing scope is reported by name on the channel.
- Older NewAPI: the 32 character system access token (`user.access_token`) from the personal settings page. Newer builds retire these legacy tokens 30 days after the first upgrade; the channel then asks for a new token.

```json
{
  "access_token": "nap_your-access-token",
  "user_id": "123"
}
```

When editing a NewAPI token/cookie channel, the form shows the saved `user_id` for reuse, while the saved cookie or access token remains hidden.

### Sub2API

Sub2API supports username/password mode and token mode.

Token mode credentials:

```json
{
  "access_token": "your-access-token",
  "refresh_token": "your-refresh-token"
}
```

`refresh_token` is optional but recommended. When present, Sub2API sessions and token-mode credentials can be refreshed automatically after access-token expiration. Without `refresh_token`, paste updated credentials when the token expires.

### Clear Login Information

The channel card menu provides a clear-login action:

- Password mode: clears only cached login sessions.
- Token mode: clears cached sessions and the saved token/cookie credential JSON.

## Notification Channel Configuration

Notification secrets, webhooks, and SMTP passwords are encrypted at rest. Add or edit a notification channel with the JSON configuration matching its type.

Notification channels can enable `proxy_enabled` individually. Telegram, Webhook, WeCom, DingTalk, Feishu, and ServerChan3 requests use proxy only when both global proxy and notification-channel proxy are enabled.

### Telegram

```json
{
  "bot_token": "1234567890:AAEh...",
  "chat_id": "-1001234567890"
}
```

### Webhook

```json
{
  "url": "https://example.com/hook",
  "method": "POST",
  "headers": {
    "Authorization": "Bearer xxx"
  }
}
```

Webhook body example:

```json
{
  "event": "announcement",
  "subject": "[UpstreamOps] xxx",
  "body": "notification body",
  "extra": {}
}
```

### Email

```json
{
  "host": "smtp.example.com",
  "port": 465,
  "use_tls": true,
  "username": "alert@example.com",
  "password": "smtp-password-or-app-password",
  "from": "alert@example.com",
  "to": ["ops@example.com"]
}
```

### WeCom

```json
{
  "webhook_url": "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxxx"
}
```

### DingTalk

```json
{
  "webhook_url": "https://oapi.dingtalk.com/robot/send?access_token=xxx",
  "secret": "SEC..."
}
```

### Feishu

```json
{
  "webhook_url": "https://open.feishu.cn/open-apis/bot/v2/hook/xxxx",
  "secret": "..."
}
```

### ServerChan3

```json
{
  "uid": "your UID",
  "sendkey": "sctp_xxx"
}
```

Messages are sent through `https://{uid}.push.ft07.com/send/{sendkey}.send`.

## Subscription Rules

Notification channels can limit which upstreams, events, or rate groups they receive. Empty value, empty string, `null`, or `[]` means all upstreams and all events.

```json
[
  { "channel_ids": [1, 2], "mode": "all" },
  { "channel_ids": [3], "mode": "groups", "groups": ["default", "pro"], "events": ["rate_changed"] },
  { "channel_ids": [4], "mode": "all", "events": ["announcement", "monitor_failed"] }
]
```

- `channel_ids`: upstream channel ID list. Historical `channel_id` single-value rules are still accepted.
- `events`: event type list. Empty means all events for that upstream.
- `mode=all`: receive all rate groups.
- `mode=groups`: receive only selected groups for rate-related events.

## Notification Event Types

- `balance_low`: balance below threshold.
- `rate_changed`: rate changed.
- `rate_structure_changed`: group structure changed.
- `rate_added`: group added. Kept for historical compatibility.
- `rate_removed`: group removed. Kept for historical compatibility.
- `announcement`: new upstream announcement.
- `login_failed`: login failed.
- `captcha_failed`: captcha solving failed.
- `monitor_failed`: balance, spending, or rate collection failed.
- `subscription_daily_remaining_low`: daily subscription remaining quota below threshold.
- `subscription_weekly_remaining_low`: weekly subscription remaining quota below threshold.
- `subscription_monthly_remaining_low`: monthly subscription remaining quota below threshold.
- `subscription_expiring`: subscription is about to expire.
- `model_eval_failed`: a model test series started failing (or failed again under the `on_fail` policy), or a plan was auto-disabled after consecutive failures.
- `model_eval_recovered`: a failing model test series passed again.
- `model_eval_run_completed`: a model test plan run finished (only with the `always` policy).
- `model_eval_budget_exceeded`: a model test run hit its cost cap or the daily budget, or a scheduled run was not started because the estimate exceeded the limit.
- `model_eval_review_pending`: a model test run finished with new results awaiting manual review (at most one summary per run).
- `model_eval_fingerprint_mismatch`: a dubias fingerprint ranking is outside the plan's expected model families.

## Request Gateway Guide

The request gateway aggregates multiple upstreams (monitored NewAPI/Sub2API channels, or direct Providers maintained inside the gateway) into a unified OpenAI / Anthropic / Responses–compatible entry. Clients hold a single **gateway key**; real upstream secrets, billing multipliers, protocol conversion, and failover are handled server-side.

### Concepts

| Concept | Description |
|---------|-------------|
| **Group** | Configuration unit: route table, group-level model map, model list, retry / failover / cooldown / first-token timeout, group UA |
| **Key** | Client auth credential bound to a group; supports quota and IP allow/deny lists; plaintext is shown only on create/reveal |
| **Route** | A schedulable upstream target: monitor channel + source group, or a direct Provider; weight, ratio conversion, protocol, UA policy |
| **Provider** | Gateway-managed base URL + API key + default billing ratio; no need to create a monitor channel first |
| **Model map** | Client model name → upstream model name; group and route maps stack (route first, then group); `"*"` wildcard supported |
| **Model list** | Exposed via `/v1/models`; modes: `auto` / `manual` / `hybrid` |

### Recommended setup

1. **Prepare upstreams**
   - Option A: an existing monitored NewAPI/Sub2API channel and the source group to use.
   - Option B: create a **Provider** on the gateway page (base URL, key, protocol, default billing ratio).
2. **Create a gateway group**
   Sort direction (ratio asc/desc), reorder-after-scan, retry/failover, optional first-token timeout, group UA.
3. **Add routes**
   Choose monitor or provider; set weight, ratio conversion, `upstream_protocol`, UA mode; optionally **Ensure upstream keys** (monitor routes only).
4. **Models**
   Configure group/route maps; use Preview / Sync / Probe to maintain the model list.
5. **Create a gateway key**
   Give clients the plaintext `sk-...` (shown once; use **Reveal** later).
6. **Client**
   Base URL points at this service (e.g. `http://host:8080`), paths under `/v1/...`, auth as below.

### Client authentication

```http
Authorization: Bearer sk-...
```

or:

```http
x-api-key: sk-...
```

Gemini `/v1beta/*` additionally accepts `x-goog-api-key: sk-...` (the Gemini SDK default) and `?key=sk-...`. The query parameter is only accepted under `/v1beta`.

Rules:

- Key must be **active**; its group must be **active**.
- If an IP allowlist is set, the request IP must match; if a denylist is set, a match rejects the request.
- If `quota > 0`, requests are rejected when `quota_used >= quota`.
- Auth failures return an error body shaped for the client protocol (OpenAI / Anthropic).

### Public endpoints (no admin login)

These paths are registered by the gateway and use a **gateway key** (separate from admin `/api/*`):

| Category | Paths |
|----------|--------|
| Discovery | `GET /v1` (also `GET /` when SPA is off) returns endpoint list |
| Models | `GET /v1/models`; Codex `GET /backend-api/codex/models`; Gemini `GET /v1beta/models` |
| Chat | `POST /v1/chat/completions`, `POST /v1/completions`; alias `POST /chat/completions` |
| Responses | `POST /v1/responses`, `POST /v1/responses/*`; aliases `/responses`, `/backend-api/codex/responses` |
| Anthropic | `POST /v1/messages`, `POST /v1/messages/count_tokens`; Antigravity prefix same as Messages |
| Gemini | `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent`, `:countTokens`; same under the Antigravity prefix `/antigravity/v1beta` |
| Passthrough | embeddings / images / videos / alpha, etc.: rewrite model then forward upstream path (no chat↔messages conversion) |
| Usage | `GET /v1/usage` (gateway key) |

Streaming: body `stream: true` (or equivalent) uses SSE. Chat streams try to force `stream_options.include_usage` so the final frame can report usage.

### Request flow (summary)

```text
Client → auth (key / IP / quota) → read body → take model
       → order schedulable routes by group policy
       → for each route:
            model map → resolve upstream protocol (auto / fixed)
            → convert body / path if needed
            → HTTP to upstream (optional first-token timeout)
            → on success: write client response (stream may convert incrementally) + record usage
            → on fail + failover allowed: temp-pause route, try next
       → all failed → return last error
```

### Protocols and conversion

| Inbound (client) | Upstream (route) | Behavior |
|------------------|------------------|----------|
| Chat | Chat | Same shape; stream may inject include_usage |
| Chat | Anthropic | body + path convert; SSE incremental or buffered |
| Chat | Responses | convert to `/v1/responses` |
| Anthropic | Anthropic | Same shape |
| Anthropic | Chat / Responses | Cross-convert |
| Responses | Chat / Anthropic / Responses | Cross-convert or same shape |
| Gemini | Chat / Anthropic / Responses | Cross-convert through Chat (including streaming) |
| Gemini | Gemini | Same shape; only the upstream model path changes |
| Chat / Anthropic / Responses | Gemini | Cross-convert through Chat (including streaming) |
| embeddings etc. | any | No chat/messages semantics; model rewrite only |

Route field `upstream_protocol`:

- `auto`: Claude-like model names → Anthropic; otherwise follow inbound (Chat inbound does **not** silently upgrade to Responses; Gemini inbound goes to Chat)
- `openai` / `openai_chat`: upstream Chat Completions
- `openai_responses`: upstream Responses
- `anthropic`: upstream Messages
- `gemini`: upstream Gemini generateContent (explicit only; `auto` never picks it)

### Scheduling and billing ratio

- Only **enabled** routes not inside a temporary pause window are scheduled.
- Order: effective ratio (group direction asc/desc) → weight → position.
- Effective ratio (aligned with monitor account sync logic):
  1. `custom` → use custom value
  2. if source group matches → live ratio with raw / ×100 / ÷100 conversion
  3. else stored “account billing ratio” on the route
  4. else conversion default
- When the group enables reorder-after-ratio-scan, ratio scan rewrites route order and billing-ratio snapshots for related groups.
- Cost: `base_cost` from model unit price × token buckets; `actual_cost = base_cost × account billing ratio` (multiplied once).
- Unit price sources, highest first:
  1. Overrides on the Prices page.
  2. models.dev reference prices, first-party providers only (openai, anthropic, google, xai, deepseek, mistral, moonshotai, zhipuai, minimax, alibaba); a model listed by several providers uses its own vendor, never a reseller price.
  3. The LiteLLM price table (`pricing.remoteURL`) fills fields models.dev lacks (priority prices, 1h cache writes, etc.) and is used as-is for image / per-request billed models.
  4. A few hardcoded fallbacks (e.g. grok-build, the deepseek-chat family).
- models.dev is synced every `pricing.modelsDevIntervalHours` (default 6) with an ETag conditional request (304 when unchanged). The trimmed result is saved to `pricing.dataDir/models_dev_prices.json`; offline, the local cache and then the snapshot built into the image are used.
- Model names are matched as given, then without the org prefix, without date / `-latest` / `-thinking` suffixes, and with `4-5` ↔ `4.5` swapped.
- Long context: models.dev context tiers are absolute prices; once the input context (input + cache reads/writes) exceeds a threshold, the whole request uses that tier.
- Reasoning tokens are priced separately when their price differs from output. Overrides can set whole-request multipliers per reasoning effort (e.g. `{"high":1.2}`; unlisted efforts are 1×).
- Cache writes: Anthropic 5m / 1h and OpenAI 30m / 12h (`cache_write_tokens_details`) are priced separately; without a dedicated price they use the normal cache-write price.

### Failover and first-token timeout

- Default failover: no response, 429, 5xx; with group “failover on 4xx”, all 4xx may failover too.
- Failed routes may get a temporary not-schedulable deadline (cooldown seconds from `gateway.tempPauseSeconds` / group config).
- Group: `retry_count`, `failover_max`, `cooldown_seconds`.
- **First-token timeout**: enabled only when another route can still be tried; the last candidate turns first-token cut-off off so a pointless timeout is avoided.
- Once valid SSE has been committed to the client, the gateway generally does not switch routes (avoids half-stream dual responses).
- A 2xx stream with no SSE event (empty stream, or a 200 carrying a JSON error body) is a failure: nothing is sent to the client, up to 2 KB of the upstream text is kept in the error detail, and the next route is tried. Comment-only frames such as `:PING` do not count as the first token.

### Model list modes

- `auto`: mainly dedupe-merge of each route’s upstream `/models` sync.
- `manual`: hand / custom list wins.
- `hybrid`: merge sync results with custom entries.
Admin UI: Preview / Sync / probe-by-model. Public `GET /v1/models` uses a short TTL cache (`gateway.modelsCacheTTLSeconds`).

### User-Agent

Route `user_agent_mode`:

- `passthrough`: do not rewrite client UA on the forward path
- `group`: use group-level UA (empty → no rewrite)
- `custom`: use route custom UA

Admin model list / probe without a client UA falls back to `upstream.userAgent` or a built-in default when empty.

### Request ID and troubleshooting

- Each request gets a gateway-owned **X-Upstream-Ops-Request-Id** (24 hex chars) used to correlate usage rows. Client `X-Request-Id` is **not** used as the primary key (avoids replay pollution).
- Client request-id headers are forwarded upstream as-is; the gateway response adds its own header without overwriting upstream/client `X-Request-Id`.
- Usage page filters by request id, model, group, success/failure; failures store a truncated upstream error summary and redacted response headers.

### Route sources: monitor vs direct Provider

| | **Monitor route** | **Provider route** |
|--|-------------------|--------------------|
| Upstream | Monitored NewAPI/Sub2API channel + source group | Gateway Provider (base URL + key) |
| Keys | **Ensure upstream keys** creates/reuses a dedicated source key | Provider’s own key; no ensure |
| Billing ratio | Live source-group ratio + conversion | Provider default billing rate (or custom) |
| Best for | Same channels as balance/rate monitoring | Ad-hoc or unmonitored direct APIs |

A group may mix both route types; scheduling and failover rules are the same.

### Usage and billing records

Each forward attempt (success or failure) tries to write a usage row, field style aligned with sub2api for reconciliation:

- Correlation: gateway request id, group, key, route, endpoint, inbound/upstream protocol
- Tokens: prompt / completion / total, plus cache read/write buckets when the upstream reports them
- Cost: `base_cost` (unit price × tokens), `actual_cost` (× account billing ratio once), plus the price source and the effective input / output / cache read / cache write unit prices used
- Latency: total latency, first-token latency (streaming)
- Outcome: success / failure; failures store truncated upstream error summary and redacted headers

Admin UI: list filters, stats aggregation, model filter options, cleanup API. Clients may call `GET /v1/usage` with a gateway key (see actual response shape).

### Compatibility paths

Besides standard `/v1/*`, aliases and multi-product paths help point existing clients at this service:

| Client-style path | Gateway behavior |
|-------------------|------------------|
| `/chat/completions`, `/embeddings` | Same as corresponding `/v1/...` Chat family |
| `/responses`, `/backend-api/codex/responses` | Responses |
| `/backend-api/codex/models` | Model list |
| `/v1beta/models/*`, `/antigravity/v1beta/models/*` | Native Gemini API: model list, generate, stream, count tokens |
| `/antigravity/v1/messages`, `/antigravity/v1/models` | Anthropic Messages / models |

Canonical list: `GET /v1` discovery payload at runtime.

### Examples

**Chat client → Claude upstream (route protocol anthropic)**

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-YOUR_GATEWAY_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-sonnet-4",
    "messages": [{"role":"user","content":"hi"}],
    "stream": false
  }'
```

**Anthropic client**

```bash
curl -s http://127.0.0.1:8080/v1/messages \
  -H "x-api-key: sk-YOUR_GATEWAY_KEY" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-sonnet-4",
    "max_tokens": 256,
    "messages": [{"role":"user","content":"hi"}]
  }'
```

**Responses client (streaming)**

```bash
curl -sN http://127.0.0.1:8080/v1/responses \
  -H "Authorization: Bearer sk-YOUR_GATEWAY_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "input": "hi",
    "stream": true
  }'
```

**Model map JSON (group or route)**

```json
{
  "gpt-4o": "gpt-4o-2024-11-20",
  "claude-sonnet-4": "claude-sonnet-4-20250514",
  "*": "gpt-4o-mini"
}
```

Exact match first, then `"*"`. When group and route maps both apply, **route map first**, then group map.

### Runtime config (`gateway` section)

Editable in `config.yaml` or system settings; **hot-reloads after Apply** (no process restart). Values ≤0 fall back to built-in defaults:

| Key | Default | Meaning |
|-----|---------|---------|
| `tempPauseSeconds` | 30 | Default route cooldown (temp not-schedulable) for new groups |
| `forwardTimeoutSeconds` | 600 | Per-upstream forward / stream drain timeout (seconds) |
| `modelsCacheTTLSeconds` | 60 | Public `GET /v1/models` cache TTL |
| `maxFailoverSwitches` | 8 | Default max failover switches for new groups |
| `routeBatchConcurrency` | 8 (cap 64) | Concurrency for batch probe / ensure / model sync |
| `usageErrorBodyBytes` | 32768 | Max error body bytes stored on usage rows |
| `usageErrorMsgRunes` | 500 | Max error summary runes |
| `usageErrorHeaderValueRunes` | 8192 | Per error response-header value truncation |
| `usageErrorHeadersJSONBytes` | 65536 | Max error headers JSON size |

Note: `upstream.timeoutSeconds` mainly affects **monitor-side** calls to upstream sites (login, sync). Gateway forward timeout is `gateway.forwardTimeoutSeconds` — do not confuse the two.

Group policy (`retry_count` / `failover_max` / `cooldown_seconds` / first-token timeout, etc.) is configured per group; empty fields fall back to gateway defaults where applicable.

### Management APIs (admin auth required)

Admin APIs live under `/api/gateway/*` with a different auth system than public `/v1/*` (admin HMAC token).

```text
GET/POST     /api/gateway/groups
PUT          /api/gateway/groups/reorder
GET/PUT/DELETE /api/gateway/groups/:id
GET/POST     /api/gateway/groups/:id/keys
GET/PUT      /api/gateway/groups/:id/routes
POST         /api/gateway/groups/:id/routes/ensure-keys
PUT          /api/gateway/groups/:id/routes/:route_id/key
GET          /api/gateway/groups/:id/models/preview
POST         /api/gateway/groups/:id/models/sync
POST         /api/gateway/groups/:id/models/test
PUT/DELETE   /api/gateway/keys/:id
POST         /api/gateway/keys/:id/reveal
POST         /api/gateway/routes/:id/clear-pause
GET/POST     /api/gateway/providers
GET          /api/gateway/providers/options
PUT/DELETE   /api/gateway/providers/:id
POST         /api/gateway/providers/:id/reveal
GET          /api/gateway/usage
GET          /api/gateway/usage/stats
GET          /api/gateway/usage/models
POST         /api/gateway/usage/cleanup
GET/PUT      /api/gateway/prices
GET          /api/gateway/prices/defaults
DELETE       /api/gateway/prices/:id
```

### Backend layout (developers)

Gateway code lives under `backend/gateway`:

- `Service`: composition root and public API delegates
- `AdminService`: groups / keys / routes / direct providers / model sync
- `Runtime`: auth, forward, streaming, usage recording
- `protocol`: Chat / Messages / Responses / Gemini conversion (including SSE state machines)
- Runtime defaults: `GatewayConfig` / `gateway.*` in `backend/config`

### FAQ

- **401 / invalid api key**: use a gateway key, not an upstream key; key and group must both be enabled.
- **No route / 502**: group has enabled routes? all temp-paused? use **Clear pause**.
- **Model 404 / upstream 400**: check mapped upstream model name and whether route `upstream_protocol` matches the real upstream.
- **Cost is 0 or wrong**: built-in prices may not cover the model; override on the Prices page; check account billing ratio vs source group.
- **Stream cut off then retry**: once SSE is committed, routes are not switched; client disconnect vs upstream error are recorded separately in usage.
- **Ensure keys failed**: monitor routes need ChannelAPI and a valid channel login; direct Providers do not use ensure.

## Model Tests Guide

### Concepts

- **Case**: a prompt plus a judge. `regex` matches only the final answer text (reasoning is excluded) using Go RE2 syntax, which has no lookaround; use forms such as `(^|\D)21(\D|$)`. `manual` stores the output as `pending_review`. The prompt is stored byte-for-byte with its SHA-256, and the case version increases whenever the prompt or judge settings change.
- **Built-in case `candy.v1`**: the `CODEX_PROMPT` from [codex-candy-eval](https://github.com/haowang02/codex-candy-eval) (commit `55905f38b5e20ef73eae6796f4eda7857fe26dbc`), with the original pattern `(?<!\d)21(?!\d)` rewritten as `(^|\D)21(\D|$)`. Like the original script, it matches the raw answer text, so an answer such as "not 21 but 29" also passes. Built-in cases can only be enabled, disabled, or cloned. If the stored prompt differs from the code, it is restored on startup, and any mismatch at run time rejects the run.
- **Built-in case `pelican.html.v1`**: asks for a complete animated HTML page of a pelican riding a bicycle through a quiet city at sunrise. The `html` judge reads only the final answer (reasoning is excluded): surrounding whitespace is trimmed, and an answer wrapped in a Markdown code fence is unwrapped with a warning (not a failure). It needs `<html` or `<!doctype html`, `</html>`, and one of `<svg`, `<style`, or `style=`. Otherwise the result fails; if it passes, the result is `pending_review`.
- **Built-in case `dubias.fingerprint.v1`**: each run uses the [dubias](https://github.com/Ikaleio/dubias) Go SDK to generate 3 random challenges (each asks for 292–332 integers from 1 to 355), sends them through the real gateway (with the plan's protocol and effort), and ranks the replies inside the reference bank with the SDK's `Analyze`, giving Top-K candidates and confidence. A plan can set expected model families (for example `claude-sonnet-4`, `gpt-5`; matched against the model id or family, exactly or as a prefix followed by a separator) and Top-K (`0` = Top-1 only). If none of the top K matches, the result fails and `model_eval_fingerprint_mismatch` is sent; without expectations the result is only recorded (status `info`, not counted in pass rates). Replies that cannot be scored (too few numbers, not model-like) and missing reference data are errors, never silent passes. **The result is only a ranking within the reference bank and is not evidence.** Tokenizer probing exists only in the TypeScript implementation and is not included.
- **Plan**: gateway key (which determines the group), models, cases, protocols, efforts, repeats, concurrency (default 2, max 16), per-item timeout (default 300 s), optional cron, and limits. A run without a plan (ad-hoc run) is not saved as a plan and sends no notifications.
- **Series**: plan × model × case × protocol × effort. Repeats inside one run are merged: any failure or error marks the series as failed.

### HTML preview and manual review

- The preview endpoint returns a wrapper page. The model HTML is sanitized on the server first (removing `<script>`, `on*` attributes, `<meta http-equiv>` including refresh redirects, `<base>`, `<link>`, `<iframe>` / `<object>` / `<embed>`, `href` / `target` on `<a>`, form targets, and every resource URL except in-page anchors and image / font `data:` URLs), a meta CSP is injected at the start of `<head>`, and content over 256 KB is truncated with a notice. The result is placed only in the `srcdoc` of an iframe with `sandbox=""` (no `allow-*`). Response headers: `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-ancestors 'self'` and `X-Content-Type-Options: nosniff`. The UI fetches the wrapper with the admin token and shows it in another `sandbox=""` iframe, so model output is never rendered in the admin page's origin. Inline CSS and SVG animations still play.
- Pending results can be reviewed from the run detail, the result detail, or the `Pending review` tab (filter by plan / run / model / case): pass or fail, an optional 1–5 score, and a note, with the reviewer (auth subject) and time recorded. The result becomes pass / fail and the run counters are recomputed; if the run is the latest run of that series, the series state is updated and `model_eval_failed` / `model_eval_recovered` follow the notification policy. Reviewing an older run changes only the result and run counters. Undoing a review returns the result to pending.
- The overview shows the total pending count; pass rates in cells exclude pending and `info` results.

### Cost control

- Before starting, the cost is estimated from the gateway pricing catalog (including price overrides). Each combination uses the token usage of its latest earlier result; without history, input is estimated from the prompt length and output from the case's max output tokens.
- If the estimate exceeds the per-run cap, or today's spend plus the estimate exceeds the global daily budget (default $10, `0` = unlimited), the run is rejected (HTTP 422 with the estimate).
- While running, actual costs are summed; once the cap or remaining daily budget is reached, remaining items become `skipped` and the run ends as `budget_exceeded`.
- A run may contain at most 50 combinations by default (global setting, a plan can override, hard cap 500).
- High-effort reasoning (`high` / `xhigh` / `max` / `auto`) shows a cost warning in the UI.

### Scheduling

- The model test scheduler runs independently of the main scheduler and scans due plans every 30 seconds. A plan is claimed with a conditional `UPDATE` on `next_run_at`, so only one instance runs it in multi-instance MySQL deployments.
- Cron uses 5 standard fields plus an IANA time zone (empty = server time zone). The minimum interval is 15 minutes.
- The next time is always computed from now, so missed slots during downtime run at most once after restart. If the previous run of the plan is still active, that slot is skipped.
- Runs on another instance are cancelled through a flag read on the next heartbeat (every 15 s). Runs whose heartbeat stops for 2 minutes are marked failed.
- A scheduled run rejected by the per-run cap disables the plan. A run rejected by the daily budget does not disable the plan, and its notification is sent at most once per day. Both cases leave a run record with the reason.
- With a consecutive failure limit set, a plan is disabled after that many consecutive runs with no passing item. Re-enabling it resets the counter.

### Notifications

Subscribe to the `Model Tests` event group in a notification channel. Notification policies:

- `on_change` (default): notify on the first failure of a series and on recovery; continued failures are not repeated.
- `on_fail`: notify on every failure and on recovery.
- `always`: like `on_change`, plus a `model_eval_run_completed` summary for every run.
- `never`: only record series state.

Two more events are deduplicated by series state and are not sent under `never`:

- `model_eval_review_pending`: a run finished with new pending reviews; at most one summary per run. A series that was already notified and still has unreviewed results is not repeated; it is counted again once all its pending results are reviewed.
- `model_eval_fingerprint_mismatch`: the fingerprint ranking is outside the expected families. Under `on_change` / `always` it is sent when a series changes from match to mismatch (or mismatches first); under `on_fail` on every mismatch. Series of the same model in one run are merged.

Messages use `ChannelID=0`, the model name as `ModelName`, and include `run_id` / `plan_id` in `Extra`. Failures of the same model in one run are merged into one message.

### Management APIs (admin auth required)

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/api/model-evals/options` | Efforts, protocols, judges, notification policies, gateway keys with group models |
| `GET` | `/api/model-evals/summary` | Model × case matrix (`days`, `plan_id`, `gateway_key_id`, `effort`) |
| `GET` / `PUT` | `/api/model-evals/settings` | Daily budget and per-run item cap |
| `GET` / `POST` | `/api/model-evals/cases` | List / create custom cases |
| `GET` / `PUT` / `DELETE` | `/api/model-evals/cases/:id` | Get / update / delete a custom case (cases used by plans cannot be deleted) |
| `PUT` | `/api/model-evals/cases/:id/enabled` | Enable or disable a case |
| `POST` | `/api/model-evals/cases/:id/clone` | Clone a case (including built-in ones) |
| `GET` / `POST` | `/api/model-evals/plans` | List / create plans |
| `GET` / `PUT` / `DELETE` | `/api/model-evals/plans/:id` | Get / update / delete a plan |
| `PUT` | `/api/model-evals/plans/:id/enabled` | Enable or disable the schedule |
| `POST` | `/api/model-evals/plans/:id/run` | Run a plan now (409 if a run is active) |
| `GET` | `/api/model-evals/plans/:id/estimate` | Estimate a plan |
| `POST` | `/api/model-evals/estimate` | Estimate an ad-hoc spec |
| `POST` | `/api/model-evals/runs` | Start an ad-hoc run |
| `GET` | `/api/model-evals/runs` | List runs (`plan_id`, `status`, `page`, `page_size`) |
| `GET` | `/api/model-evals/runs/:id` | Run detail |
| `POST` | `/api/model-evals/runs/:id/cancel` | Cancel a run; remaining items become `skipped` |
| `GET` | `/api/model-evals/runs/:id/results` | Results without large text fields |
| `GET` | `/api/model-evals/runs/:id/events` | SSE progress: `data:` frames with `type` (`progress` / `done`), `run`, and new `results` |
| `GET` | `/api/model-evals/results/:id` | Full result including answer, reasoning, and raw output |
| `GET` | `/api/model-evals/results/:id/preview` | Isolated HTML preview wrapper (`text/html` with CSP and `nosniff` headers) |
| `POST` / `DELETE` | `/api/model-evals/results/:id/review` | Submit a review (`{passed, score?, note?}`) / undo it |
| `GET` | `/api/model-evals/reviews/pending` | Pending reviews (`plan_id`, `run_id`, `model`, `case_key`, `limit`, `offset`) |
| `GET` | `/api/model-evals/fingerprint/data` | dubias reference data status, source, and license notes (never downloads) |

Run records and results are kept for `scheduler.retention.modelEvalRunsDays` days (default 90, `0` disables cleanup).

### dubias fingerprint reference data

- Code: `backend/modeleval/dubias/` vendors the dubias Go SDK unchanged (commit `6140828b5d2831af20851305f1dbd5758d2b041a`, MIT, Copyright (c) 2026 xqy2006; see `LICENSE` and `SOURCE.md` in that directory). Challenge generation, number parsing, and scoring are not rewritten.
- Data: scoring needs the reference bank (`unified_bank.json` and `shared_detector.bin`; the upstream `data/` is about 49 MB) from the dubias project. No separate license for this data was found upstream, so it is **not shipped in the binary or the Docker image**.
- Configuration:

```yaml
modelEval:
  dubias:
    dataDir: ./data/dubias        # holds unified_bank.json and shared_detector.bin
    autoDownload: false           # true: download on first use when the directory is empty
    sources: []                   # download sources; empty = https://lm.ikale.io/data/ and its jsDelivr mirror
    detectorSHA256: ""            # optional: pin the SHA-256 of shared_detector.bin (decompressed)
```

- On-demand download reads `bundle.json` and its zstd chunks, verifies the decompressed SHA-256 listed in `bundle.json` (and `detectorSHA256` when set), and writes the files atomically only after verification. Missing data, disabled download, or a failed check makes the fingerprint case an error with the reason.

## APIs and Operations

Announcement list:

```text
GET /api/announcements?page=1&page_size=20
```

Notification logs:

```text
GET /api/notifications/logs?page=1&page_size=20
```

Notification log rows include the upstream channel ID when the event is tied to a specific upstream channel.

Rate change logs:

```text
GET /api/rate-changes?page=1&page_size=20
GET /api/rate-changes?channel_id=1&page=1&page_size=20
```

Channels:

```text
GET /api/channels?page=1&page_size=20
GET /api/channels?page=1&page_size=-1
GET /api/channels?page=1&page_size=20&q=vip&status=healthy&tag=backup&sort=balance&order=desc
POST /api/channels/:id/clear-login-info
GET /api/channels/:id/upstream-catalog
```

Paged mode (with `page` / `page_size`) accepts these optional parameters; the unpaged full list ignores them:

- `q`: substring search over name, username, site URL, notes, and tags (ASCII case-insensitive), up to 200 characters.
- `status`: `healthy`, `low`, `failed`, `idle` (not yet synced), or `paused`.
- `tag`: exact match on a single tag (ASCII case-insensitive), no commas, up to 32 characters.
- `sort`: `default` (channel sort order), `name`, `username`, `health`, or `balance`; name and username put digits and symbols first, then Chinese by pinyin, then letters (case-insensitive), matching the browser's `zh-CN` order (a few polyphonic characters may differ); blank usernames and channels without a balance always come last.
- `order`: `asc` (default) or `desc`; ignored for `sort=default`.

Invalid or over-long values return 400; `total` / `pages` reflect the filtered result.

On MySQL, `q` / `tag` matching follows the database collation: the MySQL 8 default `utf8mb4_0900_ai_ci` also ignores accents, non-ASCII letter case, and full-width / half-width differences (for example, `tag=Ärger` also matches `ärger`, and `tag=vip` also matches `ＶＩＰ`).

Recharge:

```text
GET  /api/channels/:id/recharge-info
POST /api/channels/:id/recharge
```

Redeem:

```text
POST /api/channels/:id/redeem
```

Subscription:

```text
GET  /api/channels/:id/subscription-info
POST /api/channels/:id/subscription
GET  /api/channels/:id/subscription-usage
```

Captcha providers:

```text
GET    /api/captcha-configs
POST   /api/captcha-configs
PUT    /api/captcha-configs/:id
POST   /api/captcha-configs/:id/refresh-balance
DELETE /api/captcha-configs/:id
```

SSE progress endpoints:

```text
POST /api/channels/:id/test-login
POST /api/channels/:id/sync
POST /api/channels/sync-all
```

## Runtime Configuration Hot Reload

The system settings page supports runtime hot reload without restarting the service.

Hot-reloadable modules:

- `app`
- `auth`
- `scheduler`
- `notifications`
- `retention`
- `proxy`
- `upstream`
- `gateway`

Database connection, HTTP port, and log level still require restart.

## Scheduler and Retention

Default schedules:

- Balance sync: every 15 minutes.
- Rate sync: every 30 minutes.
- Subscription usage check: runs with balance sync.
- Captcha balance refresh: scheduled and manual refresh are supported.
- History cleanup: daily.
- Model test plans: scanned every 30 seconds by a separate scheduler (see Model Tests Guide).

Default retention:

- Monitor logs: 30 days.
- Balance snapshots: 90 days.
- Notification logs: 90 days.
- Upstream announcements: controlled by announcement retention days. `0` disables cleanup.
- Model test runs and results: 90 days (`modelEvalRunsDays`). Unfinished runs are not cleaned.
- Rate change logs are not cleaned by default.

## Data Security

The following sensitive fields are encrypted with `APP_SECRET`:

- Upstream account passwords.
- NewAPI cookies.
- Sub2API access tokens.
- Sub2API target Admin API Keys.
- Login session cookies and tokens.
- Notification channel secrets.
- SMTP passwords.
- Captcha provider API keys.

Important:

- `APP_SECRET` must remain stable.
- Changing `APP_SECRET` makes existing encrypted data undecryptable.
- Back up `.env` or configuration files together with the database.

## FAQ

### The page opens, but API requests fail

Check whether the backend service is running and whether reverse proxy routes `/api/*` correctly.

Frontend development URL:

```text
http://127.0.0.1:3010
```

Backend URL:

```text
http://127.0.0.1:8418
```

### Upstream login fails

Check the site URL, username, password, Turnstile requirement, captcha provider configuration, and whether token or cookie credentials have expired.

### Announcements are not pushed

Check whether the first announcement baseline sync has completed, rate sync runs successfully, notification channels are enabled, subscription rules include the upstream, and failed notification logs exist.

### Rate changes are not pushed

Check the minimum change percentage, notification subscription groups, and rate change history.

### Added or removed groups are not pushed

Added and removed groups are merged into a `rate_structure_changed` notification for the same scan. If a notification channel uses `mode=groups`, the added/removed list is filtered by subscribed groups before generating the notification.

The first rate sync only creates a baseline and does not push all existing groups as newly added groups.

### Low-balance alerts repeat too rarely

Check the low-balance alert cooldown in system settings. Cooldown state is stored in the database and survives restarts.

## License

MIT
