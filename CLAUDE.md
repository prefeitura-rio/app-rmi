# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Essential Commands

The project uses [Just](https://github.com/casey/just) for task automation. All commands are in the `justfile`:

### Development Workflow
```bash
just build          # Build API server (cmd/api/main.go)
just build-sync      # Build sync worker (cmd/sync/main.go) 
just build-all       # Build both services
just lint            # Run golangci-lint (installs if needed)
just fmt             # Format code with go fmt
just test            # Run tests
just test-race       # Run tests with race detection
just clean           # Clean test cache and coverage files
```

### Running Services
```bash
just run             # Run API server with hot reload (port 8080)
just run-sync        # Run sync worker
just dev             # Run API with air hot reload
```

**Important**: The system has TWO services that must run together:
- **API server** (`cmd/api/main.go`) - handles HTTP requests  
- **Sync worker** (`cmd/sync/main.go`) - processes background jobs

### Testing
```bash
just test-cpf <CPF>                    # Test with specific CPF
just test-coverage                     # Generate coverage report
just test-e2e-local                    # E2E suite (tests/e2e) against a local API + sync worker on real MongoDB/Redis (just start-deps first)
./scripts/test_api.sh <CPF> --auto-token --skip-phone  # Full API test
```

### Docker Operations
```bash
just docker-build     # Build container
just start-deps       # Start MongoDB & Redis containers
just stop-deps        # Stop dependency containers
```

## Architecture Overview

### Dual-Service Architecture
- **API Service**: Gin HTTP server handling REST endpoints with authentication, validation, caching
- **Sync Worker**: Background service processing Redis queues for MongoDB operations
- **Communication**: Redis queues bridge API writes to MongoDB persistence

### Multi-Level Caching Strategy
- **Write Buffer**: Redis cache for immediate writes (`<type>:write:<key>`)
- **Read Cache**: Redis cache for read optimization (`<type>:cache:<key>`)
- **DataManager**: Orchestrates cache-first reads with MongoDB fallback
- **Batched Operations**: `getBatchedSelfDeclaredData()` reduces Redis calls from 5→2

### Core Services Architecture

#### Configuration (`internal/config/`)
- **Environment-based**: All settings via environment variables
- **Redis Cluster Support**: Auto-switching between single/cluster modes
- **Performance Optimized**: Pool sizes, timeouts, connection management

#### Data Layer (`internal/services/`)
- **DataManager**: Multi-level cache orchestration
- **CacheService**: Unified cache operations for all data types
- **SyncWorker**: Round-robin queue processing with 50ms intervals
- **BatchOperations**: Pipeline Redis operations for performance

#### Handlers (`internal/handlers/`)
- **Citizen Data**: CPF-based citizen data with self-declared overlays
- **Phone Operations**: Phone validation, opt-in/opt-out, quarantine
- **Beta Groups**: WhatsApp bot beta testing management

### Database Collections Structure
- **Citizens**: Base citizen data (governo data)
- **SelfDeclared**: User-submitted address/phone/email/ethnicity
- **PhoneMapping**: Phone→CPF mappings with status tracking
- **OptInHistory**: Complete opt-in/opt-out audit trail
- **BetaGroups**: WhatsApp beta testing groups
- **AuditLogs**: System audit trail with TTL cleanup

### Performance Optimizations

#### Redis Performance
- **Cluster Support**: Production Redis cluster with optimized settings
- **Connection Pools**: 200 connections (vs 50), 50 min idle (vs 20)
- **Batched Operations**: Pipeline multiple Redis calls
- **Enhanced Monitoring**: 10s intervals with progressive alerting

#### MongoDB Performance  
- **Connection Pools**: 1000 max, 50 min warm connections
- **Write Concerns**: W=0 for performance collections, W=1 for data integrity
- **Compression**: Snappy compression for CPU efficiency
- **Query Timeouts**: 10s default with projection support

#### Sync Worker Performance
- **Parallel Processing**: Round-robin across queues (rotating start index each cycle so later queues are not starved)
- **Non-blocking**: RPop instead of blocking BRPop
- **Job Limiting**: Max 3 jobs per 50ms cycle to prevent overwhelming
- **Avatar cleanup**: `DeleteAvatar` queues a `SyncJob` (type `user_config`, `data.type = avatar_cleanup`) on `sync:queue:user_config`, dispatched to `handleAvatarCleanup` (`internal/services/avatar_cleanup_job.go`). The legacy list `user_config:write` is never consumed; on start the worker migrates `avatar_cleanup` payloads left there to the sync queue (LREM before LPUSH, up to 1000 per start). The cleanup first sets `avatar_cleanup:deleted:<id>` (24h), then reads the matching user configs with one cursor (`avatar_id` has no index) and unsets `avatar_id` in batches of 500 (by `_id`) and, after each batch, deletes `user_config:cache:<cpf>` and strips the avatar from a pending `user_config:write:<cpf>` (compare-and-set keeping the TTL), detached from the job deadline (the job has `avatarCleanupJobTimeout`, 5 min); a `user_config` sync job whose `avatar_id` has that marker drops it (and `$unset`s it) instead of writing it back
- **Queue list**: `syncQueueNames()` is the single list of queues; the worker consumes it, the DLQ scan (`monitoredDLQQueues`, at start and every 5 min, gauge `rmi_sync_queue_depth{queue="dlq_<fila>"}` also at 0) and the backlog scan (`scanQueueDepths`, one Redis pipeline of `LLEN syncQueueKey(<fila>)` at start and every 15 s, gauge `rmi_sync_queue_depth{queue="<fila>"}` also at 0) derive from it. Backlog queries (e.g. the commented KEDA ScaledObject) filter `queue!~"dlq_.*"`. A new queue goes there only
- **DLQ error redaction (DEV-1031)**: before DEV-1030 the `error` of a DLQ item could hold the whole Salesforce response body (personal data). `SyncService.Start` runs `startDLQErrorRedaction` in the background at every start (`internal/services/dlq_error_redaction.go`, up to `dlqErrorSweepTimeout`, 5 min; cancelled by `Stop`): for the DLQ of every queue in `syncQueueNames()` (plus `sync:dlq:<fila>` without hash tag for the reliable queues, where older versions wrote) it reads the list in pages from the tail and rewrites only the top-level `error` value of the items that still hold a body: `salesforce API status N: <body>` becomes `salesforce API status N (response body: <bytes> bytes[, keys: <names>])` (the DEV-1030 form) and `failed to decode salesforce create response: <body prefix>` becomes `…: unexpected body (size unavailable)`. The envelope form (`code (message)`), the DEV-1030 forms and any other text are left alone, so the step is idempotent. Everything else of the item stays byte for byte (the value is spliced, never re-marshalled); the swap is a Lua compare-and-set (`LINDEX` + `LSET`, negative indexes, so jobs pushed to the head do not move it) and a conflict is retried in the next pass (3 passes). It is content-based, not tied to a queue, and logs only counts (`dlq error redaction finished`, `dlq error redaction rewrote items`), never an item. A new client that puts an upstream body in an error text needs its own pattern there. **DEV-1042**: the same sweep also rewrites the request URL that versions before DEV-1035 left in `error` (the Salesforce URL has the CPF in its path: `/api/private/cidadao/{cpf}[/anonimizar|/exportar|/consentimento]`): `failed to execute salesforce request: <Op> "<url>": <cause>` becomes `failed to execute salesforce request: <METHOD>: <cause>` (the `clients.SalesforceTransportError` form) and `failed to create salesforce request: parse "<url>": <reason>` becomes `failed to create salesforce request: <reason>` (`redactSalesforceRequestURL`: the `*url.Error` text `<Op> <%q of the URL>: <cause>` is read with `strconv.QuotedPrefix`; the cause stays, and becomes `request failed` when it is empty, unreadable, still holds a `://` URL or looks like another `*url.Error`). The form since DEV-1035 has no `<Op> "` after the marker, so it is left alone and the step stays idempotent; `redactSalesforceError` runs both redactions on the `error` value. A new client whose `http.Client.Do` error carries an identifier in the URL needs its own pattern there. **DEV-1067**: the same sweep also rewrites the MongoDB duplicate key text (E11000) that versions before DEV-1058 left in `error` (e.g. `failed to apply salesforce delta to self_declared: write exception: write errors: [E11000 duplicate key error collection: <db>.<coll> index: cpf_1 dup key: { cpf: "<CPF>" }]`): `redactMongoDuplicateKey` applies `pii.RedactDuplicateKey` to the `error` value (everything after the first `dup key:` is cut, never parsed; the text before the server message, the code 11000 and the index name stay: `…write errors: [duplicate key error (code 11000, index cpf_1)]`), after the Salesforce redactions and through `redactDLQErrorText`, the single entry point `redactDLQItemError` calls. The redacted text has no `dup key:`, so the step stays idempotent, and the replacement is the same compare-and-set as before; nothing else of the item changes. A new write to a collection with a unique index on a CPF or phone needs no new pattern (the match is on the `dup key:` marker, not on a queue or a collection)
- **Metrics**: the worker serves `GET /metrics` on `METRICS_PORT` (default 9090, `0` disables; `observability.NewMetricsServer`) with `rmi_sync_*` and `rmi_degraded_mode_active`; the API serves `/metrics` on `PORT`. The `status` label of `app_rmi_request_duration_seconds` is the HTTP code (`strconv.Itoa`)
- **Alert rules**: `internal/observability/alerts/rmi-alerts.rules.yml` (Prometheus rule file, `groups:`; not in `k8s/<env>/kustomization.yaml`, loading it into Prometheus and routing are the Infra lane's) with promtool unit tests in `rmi-alerts.test.yml` (`just test-alerts`, needs promtool 3.x; the PR Quality Gate job `alert-rules` runs it with promtool 3.2.1, the Prometheus of `istio-system`, pinned with sha256: bump `PROMETHEUS_VERSION`/`PROMETHEUS_SHA256` together with that Prometheus). `TestAlertRules` checks every rule has `for`, `severity`, `service`, `summary`/`description`/`runbook_url`, a firing promtool case, and references only metrics exported by `metrics.go`: renaming a metric means updating the rules. Alerts: 5xx > 2% in 5 min, p95 > 1 s in 10 min (all routes but `/metrics` and `/v1/health`), > 3 restarts in 15 min and CrashLoopBackOff (kube-state-metrics), queue backlog > 100 for 10 min (calibrable), DLQ larger than 15 min ago

### Authentication & Security
- **Keycloak Integration**: JWT token validation via middleware
- **CORS allowlist**: `middleware.CORS` with `config.DefaultCORSAllowedOrigins` (`https://pref.rio`, `https://admin.pref.rio`, `https://staging.app.dados.rio`, `https://admin.staging.app.dados.rio`); `CORS_ALLOWED_ORIGINS` (comma-separated) replaces the defaults, unset or blank keeps them — replaces open `cors.Default()`; unknown origins get no `Access-Control-*` headers (403 from gin-contrib/cors)
- **Route Protection**: Protected citizen data; `GET /v1/phone/{phone}/status`, `GET /v1/phone/{phone}/beta-status`, `POST /v1/validate/phone` and `POST /v1/validate/email` also require a JWT (`registerPhoneLookupRoutes` in `cmd/api/main.go`), as the gateway does. Public without token: health, `/v1/config/*`, `/v1/citizen/*/options`, `GET /v1/avatars`, departments, CNAE, notification categories and `GET /v1/maintenance-request/{protocolo}`
- **Audit Trail**: Comprehensive logging with async workers
- **Input Validation**: CPF, phone number, data format validation
- **Phone routes with the CPF in the body** (`/v1/phone/{phone}/opt-in|opt-out|bind|reject-registration|validate-registration|citizen`): `RequireOwnCPF()` does not apply (no `:cpf` in the URL), so `PhoneHandlers.validateCPFAccess(c, cpf)` enforces it: admin/trusted service client (`HasAdminPrivileges`) or `cpf` == JWT `preferred_username`, else 403. `opt-out`, `citizen` and `reject-registration` also check the CPF already bound to the phone (`PhoneMappingService.GetBoundCPF`); a citizen cannot opt out a phone without a bound CPF. `opt-in` and `bind` never move a phone with an **active** binding to another CPF unless the caller has `HasAdminPrivileges` (the bot/trusted service client or admin): a citizen gets 409 (`services.ErrPhoneBoundToAnotherCPF`, checked before the write and repeated in the `UpdateOne` filter); a binding that is not active (`blocked` after opt-out or reject, `quarantined`) or has no CPF is free (DEV-245).

### Audit Logging System
- **Automatic Audit Middleware**: All PUT/POST/DELETE/PATCH requests are automatically logged via `middleware.AuditMiddleware()`
- **Audit Coverage**: Captures endpoint, HTTP method, requester info, request body, timestamp, IP address, user agent
- **Async Processing**: Audit logs processed asynchronously with batched MongoDB inserts (W=0 write concern)
- **Resource Mapping**: Automatic extraction of resource type from request path
- **CPF Extraction**: Attempts to extract CPF from URL params, authenticated claims, or request body
- **Status Filtering**: Only logs successful requests (2xx status codes)
- **Response status**: `metadata.response_status` is the HTTP code as decimal text (`strconv.Itoa`, e.g. `"201"`); documents written before DEV-384 hold a Unicode character (`"È"` for 200) and were not backfilled
- **Body storage**: Request bodies truncated to 1000 characters; **not redacted** — may contain telefone, e-mail, endereço and other PII from write payloads. CPF on the audit document stays in clear text for rastreabilidade (by design; not masked like SigNoz logs/traces)
- **MANDATORY REQUIREMENT**: All new write endpoints (POST/PUT/DELETE/PATCH) are automatically audited - no manual audit logging needed in handlers
- **Location**: Audit middleware at `internal/middleware/audit.go`, integrated in main router before all routes

### CPF masking in logs and traces (LGPD)
- Never use `zap.String("cpf", …)` or `attribute.String("cpf", …)` outside `observability` helpers
- Use `observability.CPFField(cpf)` / `observability.CPFAttr(cpf)` (sole mask: `observability.MaskCPF`)
- Phone: `observability.PhoneField(phone)` / `PhonesField(phones)` / `PhoneAttr(phone)` (`MaskPhone` keeps DDI, DDD and the last 4 digits); never `zap.String("phone_number"|"phone", …)`
- Person name: `observability.NameField(name)` (`MaskName`; `utils.MaskName` delegates to it); names of other things use a specific key (`avatar_name`, `group_name`, `circuit_breaker`), never `name`/`nome`
- Birth date is never logged nor recorded in spans
- Cache/data/Redis keys carry CPF or phone (`citizen:write:<cpf>`, `memory:<phone>:<name>`): log them with `observability.KeyField(key)` / `CacheKeyField(key)` (or `observability.MaskCacheKey`), never `zap.String("key"|"cache_key"|"write_key", …)`. `MaskCacheKey` (implemented in `internal/pii`, importable by `redisclient` without a cycle) keeps the type/prefix and replaces CPF, phone and e-mail segments by `***`; `redisclient` masks `redis.key`, `redis.keys` and `redis.pattern`
- Request paths and queries carry CPF/phone in route params (`/v1/citizen/<cpf>/…`, `/v1/memory/<phone>`): log them with `observability.PathField(path)` / `QueryField(rawQuery)` (or `MaskURLPath` / `MaskQuery` / `MaskURL` for spans and metric labels), or use the route `c.FullPath()`; never `zap.String("path"|"query"|"endpoint", c.Request.URL…)` nor `attribute.String("http.url", c.Request.URL.String())`. `pii.MaskURLPath` replaces by `***` every segment that `MaskCacheKey` treats as personal data (only digits and separators with 8+ digits, or an `@`; so a numeric protocol number is masked too) or that embeds 10+ consecutive digits; `MaskQuery` does the same on each unescaped value and replaces a whole parameter whose name looks like personal data. `RequestLogger` and `RequestTiming` (`request completed`) and the `app_rmi_request_duration_seconds` `path` label use them
- Panics: the router uses `middleware.Recovery()`, never `gin.Recovery()` nor `gin.Default()` (which dump the raw request line, with CPF/phone in the path, and headers to stderr). It logs `panic recovered` with the route, the masked path and the panic value masked token by token, and answers 500
- MongoDB filters are never logged (`zap.Any("filter", …)`): log only the field name (`filter_field`)
- OTP/verification codes are never logged nor recorded in spans; error messages never format a CPF or phone in clear (use `observability.MaskCPF` or leave the value out)
- `utils.AddSpanAttribute` / `RecordErrorInSpan` / `TraceOperation` / `TraceEndpointStep` mask CPF, phone and name values by key (last dotted segment, e.g. `input.cpf`, `response.name`), mask cache keys (`cache.key`), redact OTP keys (`code`, `otp`), raw self-declared values (`input.valor`, `invalid_value`, `validated_value`, `new_ethnicity|gender|family_income|education|disability`) and e-mail keys (`email`, `*_email`, `email_address`, `email_prefix`, e.g. `parse.email`) as `[REDACTED]`, and drop birth-date keys. A rejected self-declared value (e-mail included) goes to the span only as its length (`invalid_value_length`) and never into the error message
- E-mail address: never in clear in logs or raw `attribute.*`; log `utils.MaskEmail(email)` or only the length (`email_length`). `POST /v1/validate/email` records only `input.email_length` and never the `net/mail` parse error (it echoes the submitted text)
- Upstream error bodies (DEV-1030): the Salesforce citizen API echoes nome, e-mail, telefone, endereço and data de nascimento in error responses, so `clients.SalesforceAPIError.Error()` never includes `Body`; it carries the HTTP status, the `code`/`message` of the `errors` envelope (cut at 64 and 200 runes), `CorrelationID` (`X-Correlation-Id`/`X-Request-Id`, only when it looks like an id) and, without an envelope, `BodyBytes` and the sorted `BodyKeys` (names of the top-level keys, never values). `Error()` reaches the sync worker logs (`sync job completed`, `job moved to DLQ`) and `DLQJob.Error`, so a new client must not put a response body in an error or a log either. `Body` stays only for control flow (409 anonimização payload) and the proxy passthrough
- Upstream error bodies, Data Relay and SFMC (DEV-1032): the same rule holds for the other integrations. `pii.SummarizeResponse(header, body)` (`internal/pii/response.go`) turns a non-2xx response into a `ResponseSummary` with no value from the body: `CorrelationID` (`X-Correlation-Id`/`X-Request-Id`, only when it looks like an id), `Code` (top-level `code`/`error_code`/`errorCode`, kept only when it is an identifier that starts with a letter or a number of up to six digits; free text such as `message`/`detail`/`input` is never kept, since a validation error repeats the submitted e-mail or phone), `BodyBytes` and the sorted `BodyKeys` (identifier-like names only, at most 20). `clients.DataRelayAPIError` (`errors.As` gives `StatusCode`) embeds it: `Error()` is `data relay API returned status <n> (response body: <bytes> bytes, keys: …, code: …, correlation_id: …)`, which is what the sync worker logs, `DLQJob.Error` and `VehicleConductor.email_last_error` hold. `utils.SendMarketingCloudOTP` logs `status_code`, `response_body_bytes`, `response_body_fields`, `response_error_code` and `correlation_id`, never `response_body`. **DEV-1060**: the Wetalkie HSM send (`utils.SendWhatsAppMessage`, the default `VERIFICATION_PROVIDER`) does the same through `logWhatsAppMessageFailure`: its error response is `{"statusCode","message"}` and the free-text `message` may repeat the phone number and the OTP of the request, so it is never decoded, logged nor put in the error; the error is `message request failed with status: <n>` (what `failed to send WhatsApp message`, `failed to create phone verification` and the 500 of `PUT /v1/citizen/{cpf}/phone` carry) and the `message request failed` log holds the summary fields above. A new integration summarizes its error responses the same way instead of formatting or logging the body; the log field names avoid `*_keys`/`code` (the CPF-masking check treats those as cache keys and OTP codes)
- Upstream transport errors (DEV-1035): `http.Client.Do` returns a `*url.Error` whose text carries the whole request URL, and the Salesforce URL has the CPF in its path (`/api/private/cidadao/{cpf}`, `/anonimizar`, `/exportar`, `/consentimento`), so `doJSONBytesOnce` never wraps it: a failed exchange is a `clients.SalesforceTransportError` (`failed to execute salesforce request: <METHOD>: <cause>`, e.g. `dial tcp …: connect: connection refused`) whose `Unwrap` is the cause (`errors.Is(err, context.DeadlineExceeded)` and `net.Error` keep working) and `isSalesforceHTTPRetryable` keys on the type; a request that cannot be built goes through `withoutRequestURL` too. A new client that puts an identifier in the path must do the same with the error of `Do` and `http.NewRequest*`
- MongoDB duplicate key errors (DEV-1058): the server always puts the values of the violated unique index in the E11000 text (`write exception: write errors: [E11000 duplicate key error collection: <db>.<coll> index: <name> dup key: { cpf: "…", phone_number: "…" }]`: CPF and phone for `cpf_1_phone_number_1` of the verification collection and `phone_number_1_memory_name_1` of chat memory), so that text never goes to a log, a span, a job field or a response. `observability.MongoErrorField(err)` replaces `zap.Error(err)` for the error of a write to such a collection (a duplicate key becomes `error=…[duplicate key error (code 11000, index <name>)]` plus `mongo_error_code` and `mongo_index`; any other error is logged as before); `observability.SafeMongoError(err)` returns the same error without the values (`*observability.MongoDuplicateKeyError`, whose `Unwrap` keeps `mongo.IsDuplicateKeyError` and `errors.As` working for control flow), for an error that is returned, wrapped or recorded. `pii.ParseDuplicateKey`/`pii.RedactDuplicateKey` do it on text (the values are not escaped in the server message, so everything after the first `dup key:` is cut, never parsed). `utils.RecordErrorInSpan` applies `SafeMongoError`, so a raw driver error is recorded safely in every span; the 500 of `PUT /v1/citizen/{cpf}/phone` for the collision of two identical requests answers `a verification for this phone number is already in progress` instead of the driver text. A new write to a collection with a unique index on a CPF or phone number logs and records its error this way; `scripts/check_cpf_log_masking.sh` cannot see it, because the value comes from the driver message. The success log of an audit event (`resource_id` is the CPF for the self-declared updates) goes through `observability.MaskCacheKey`. Items that were already in a DLQ before DEV-1058 are rewritten by the DLQ error redaction sweep at every worker start (DEV-1067)
- CI/`just lint` runs `scripts/check_cpf_log_masking.sh` so new unmasked CPF, phone, name, birth-date, cache-key, request path/query, Mongo-filter or OTP logs/spans (and error messages with CPF/phone or a raw self-declared `.Valor`, self-declared value keys in logs or raw `attribute.*`, e-mail keys in logs or raw `attribute.*` without `utils.MaskEmail`, or a gin recovery middleware) fail the build

### Monitoring & Observability
- **OpenTelemetry**: Request tracing with span context
- **Prometheus Metrics**: Performance counters
- **Structured Logging**: Zap logger with performance monitoring
- **Health Checks**: `/v1/health` endpoint with dependency status

## Important Development Notes

### The "Commit Thing"
When asked to do the "commit thing":
1. Format code: `just fmt`
2. Check build: `just build` and `just lint` 
3. Review staged changes with `git diff --staged`
4. Use conventional commits format
5. Commit with meaningful message

### Redis Cluster Configuration
- **Local Development**: Single Redis instance (default)
- **Production**: Redis cluster via `REDIS_CLUSTER_ENABLED=true`
- **Environment Variables**: `REDIS_CLUSTER_ADDRS`, `REDIS_CLUSTER_PASSWORD`

### Transactional Email (Data Relay)
- **Client**: `internal/clients/data_relay_client.go` — `POST {DATA_RELAY_BASE_URL}/data/mailman` with `X-Api-Key`
- **Sender**: Sync worker uses `DataRelayEmailSender` when `DATA_RELAY_BASE_URL` and `DATA_RELAY_API_KEY` are set; otherwise `LoggingEmailSender`
- **Queue**: Mobilidade conductor invites enqueue `mobilidade_invite_email` jobs processed by the sync worker
- **Status on link**: `email_status` (`pending|queued|sent|failed`) + `email_attempted_at` / `email_last_error` on `VehicleConductor`

### Salesforce Person Account Sync (bidirectional)
- **Client**: `internal/clients/salesforce_client.go` — `POST/GET/PATCH {SALESFORCE_BASE_URL}/api/private/cidadao` with `Authorization: Bearer` only (same JWT as RMI; no OAuth). `/api/private` is a fixed client base path.
- **Auth**: login/proxies forward the user JWT; outbound push reuses the JWT stored on the sync job from `AuthMiddleware` → `DataManager.Write`. Webhook accepts only Keycloak JWTs whose `azp` is in `SALESFORCE_WEBHOOK_CLIENTS` (Salesforce service client).
- **Login sync**: `GET /v1/auth/validate` — GET SF → match / silent email PATCH / POST create on 404 (`contaOrigem: Portal Pref.Rio`); uses CPF/name/email from JWT (not `phone_number`). Phone DDI `55` prefix still applies on outbound push from self_declared data.
- **Outbound (RMI → SF)**: after successful citizen/self_declared sync (`handleSyncSuccess`), enqueue `salesforce_push` unless `origin=salesforce`. JWT is captured on sync jobs only when `SYNC_JOB_BEARER_ENCRYPTION_KEY` is set (AES-256-GCM `enc:v1:…` on `SyncJob.BearerToken`; never plaintext; stripped from DLQ). `salesforce_push` enqueue fails without the key. Expired JWT / Salesforce 401 are non-retryable (straight to DLQ).
- **Inbound (SF → RMI)**: webhook `{cpf, evento, updatedAt?, dados?}`. `evento=atualizacao` (default): `dados` = **delta** (required; max 64KB; ausente=não alterar, null=limpar, \"\"=vazio); merge `consentimento[]` into `salesforce_consentimentos`. `evento=anonimizacao` (RTBF complete): `dados` omitted/ignored — full wipe of SF mirror (`self_declared` PII + clear `salesforce_consentimentos`, set `salesforce_anonymized`). Neither path writes `citizens`, RMI `opt_in`, or `category_opt_ins`. `salesforce_updated_at` stamped **after** mutations (per-CPF Redis lock + CAS; `updatedAt` max 64 chars). Queues `salesforce_sync` / `salesforce_push` use reliable inflight (RPOPLPUSH) like Mobilidade. No GET back, no push back.
- **Proxies (user JWT, additive under `/v1/salesforce`)**: consentimento, exportar, anonimizar (+ polling), chamados list/detail — do not alter `/v1/citizen` behavior. Anonimização polling fails closed: persist `numeroSolicitacao→CPF` in Redis at POST; GET without CPF in the upstream payload requires that mapping.
- **Consentimento PATCH**: `categoria` must be a Salesforce picklist value (e.g. `PREF_Lembrete_Pagamento`, not free text). Upstream JWT policy returns 400 (missing token) / 401 (invalid) before Mule — not RMI `errors[]`.

### Public SGRC lookup by protocol (chamados históricos do 1746)
- **Route**: `GET /v1/maintenance-request/{protocolo}` (`internal/handlers/maintenance_request_public.go`), no `AuthMiddleware`; the gateway action must be `public` in Heimdall/Cerbos. `GET /v1/citizen/{cpf}/maintenance-request` returns `protocolos[]` and, during transition, scalar `protocolo` (set when there is exactly one code).
- **Read source flag**: `MONGODB_MAINTENANCE_REQUEST_SGRC_ENABLED` (default `false`, process start only). `false` → `MONGODB_MAINTENANCE_REQUEST_COLLECTION`; `true` → `MONGODB_MAINTENANCE_REQUEST_SGRC_COLLECTION` (default `maintenance_requests_sgrc`, not required at boot). Cache keys include the source (`legacy`/`sgrc`).
- **Never trust an unverified JWT on a public route**: for `public` actions Cerbos skips token validation and Istio has no `RequestAuthentication` for RMI, so `extractClaims` (decode only) is unsafe there. The owner view (`titular`, `logradouro`, `descricao`) requires `middleware.JWTVerifier` (RS256 signature against the JWKS of `JWT_ISSUER_URL`, issuer, `exp`); no issuer, JWKS down, or any verification error → public view. Empty `JWT_ISSUER_URL` disables the verifier (startup WARN + `jwt_verifier_enabled=false`). Bearer present but owner view locked logs `maintenance request owner view not unlocked` with `verify_reason` (`verifier_disabled`/`verify_failed`/`no_bearer`) at info/warn — not Debug-only.
- **Public view**: never CPF, `descricao`, `logradouro`, `numero`, `endereco`, `_id` or per-CPF totals; `andamentos` only with `fl_publico` set (`models.BSONFlag`); internal andamento fields are not serialized.
- **Data contract** (BigQuery `chamado_protocolos_andamentos` → Airbyte → `maintenance_requests_sgrc`, one doc per chamado): `id_chamado` (int), `descricao_chamado`, `data_prevista_atendimento`, `protocolos[] {codigo_protocolo, cpf}`, `bairro`/`logradouro`/`numero`/`complemento`/`referencia`/`cep`, `unidade_organizacional_responsavel_atual`, `andamentos[] {id_andamento, data, descricao, nome_unidade_organizacional, fl_publico}`, `loaded_at`. API exposes `protocolos: string[]` (codes) plus transitional scalar `protocolo` when there is exactly one code; also `descricao`, `data_alvo_finalizacao`, `nome_unidade_organizacional`. CPF for list/owner comes from `protocolos.cpf` (no top-level cpf). Indexes: legacy `cpf_1`/`protocolo_1`; SGRC `protocolos.cpf_1` / `protocolos.codigo_protocolo_1` (non-unique).

### Mobilidade: fiscalização (SEOP, portal-interno)
- **Routes** (`internal/handlers/vehicle_inspection.go`, group `/v1/mobilidade/inspection` in `cmd/api/main.go`, `AuthMiddleware` + `RequireMobilidadeInspector`): `GET /people/{cpf}` (person + every active equipment as owner or **accepted** conductor, with `serial_alert`; 404 when no active vehicle) and `GET /vehicles?serial_number=` (every registration of a serial number + `alert`; an unregistered serial answers 200 with empty `records`). Read only. They expose registrations of any citizen, so they never use `RequireOwnCPF`.
- **Authorization** (`internal/middleware/mobilidade_inspector.go`): `HasAdminPrivileges` in the JWT passes; otherwise Heimdall `GET {HEIMDALL_BASE_URL}/api/v1/users/me` with the caller's bearer must list `admin`, `superadmin`, `cadmicro:admin` or `cadmicro:editor` (the two cadmicro roles are equivalent for now). Fail closed: Heimdall error/timeout/redirect = 503, no role = 403, Heimdall 401 = 401, `HEIMDALL_BASE_URL` empty = JWT admins only (startup WARN). Answers are cached in memory by SHA-256 of the token (60 s allowed, capped by the token `exp`; 10 s denied; errors never cached; singleflight per token; 10k entries). The Heimdall lookup is also what validates the token (`AuthMiddleware` only decodes it).
- **Serial number**: `serial_number` is validated like the Superapp form (trimmed, 4-40 chars, letters/digits/hyphen) on create and PATCH, and `serial_number_normalized` (`models.NormalizeVehicleSerialNumber`: upper case, only A-Z0-9; O/0 and I/1 are NOT merged) is stored with it and kept in sync by `UpdateVehicle`. `idx_mobilidade_vehicles_serial_normalized` (`serial_number_normalized`, `created_at`) is deliberately **not partial**: soft-deleted vehicles are the history shown to inspectors. Vehicles created before the field existed need `go run ./scripts/backfill_mobilidade_serial_normalized` (idempotent, batched); until then their duplicates are not detected.
- **Alert** (`computeSerialAlert`): `high` = 2+ active registrations of different owners and at most one catalog brand (free text/"Outro" counts as unknown); `medium` = different owners, 2+ different catalog brands; `info` = same owner twice, or a deleted registration of someone who is not an active owner; `none` otherwise. `low_confidence` = a single repeated character or 5+ active registrations. It is a hint to check the documents (resale without de-registration and typos look the same), never proof of theft. Citizens are not told about it (Superapp neither blocks nor warns on a duplicate serial).
- **Performance**: only indexed equality reads (`owner_cpf` partial index, `conductor_cpf`+`status`, `vehicle_id`+`status`, `serial_number_normalized`, `_id`); independent queries run in parallel (`errgroup`); catalog names and contacts are batched. Contacts (`loadContacts`) are read straight from MongoDB (`citizens` and `self_declared` by `cpf_1`, two queries) instead of the DataManager: a citizen without a self-declared document is the common case and counts as a failure of the DataManager circuit breaker, which would blank names under load. Lists are capped (20 active, 20 previous, 100 read per serial, 50 conductors per vehicle). `TestInspection_QueriesUseIndexes` asserts the plans use the indexes (no COLLSCAN).
- **Audit**: every read is an `AuditActionRead` event (`mobilidade_inspection` for the person, one event per person shown for the serial search under `mobilidade_inspection_serial`), with `cpf` = the citizen read and `user_id` = the agent's CPF. A failure to write the event is logged and does not block the lookup. The serial search stores the normalized serial, never the typed text.
- **Files**: the responses carry the stable GCS object URLs only; the portal-interno signs the reads (the RMI has no GCS credentials).

### CF Lookup jobs (Clínica da Família via MCP)
- **Flow**: wallet tries a synchronous MCP lookup (`CF_LOOKUP_SYNC_TIMEOUT`, 15s); on failure it enqueues a `cf_lookup` job (deduped per CPF by `cf_lookup:pending:<cpf>`, 1h) processed by the sync worker (`handleCFLookupJob` → `PerformCFLookup` → `MCPClient.FindNearestCF`).
- **MCP session**: `MCPClient.initializeSession` opens it as Streamable HTTP defines: `POST initialize` without session header, then `notifications/initialized`. The `Mcp-Session-Id` of the initialize response, when present, goes on every later request; the app-mcp-server runs stateless (`MCP_STATELESS_HTTP=true`) and returns none, so the requests go without the header. Never depend on `HEAD` (it answers 405/404 without a session).
- **MCP URL and redirects**: `NewMCPClient` trims spaces and trailing slashes from `MCP_SERVER_URL` (the gateway answers `POST …/mcp/mcp/` with a 307 to `http://…/mcp`, a 404). The HTTP client never follows redirects (that would resend the bearer token, even over plain HTTP): a 3xx becomes `MCPHTTPStatusError` (category `server`) whose message points at `MCP_SERVER_URL`.
- **Timeout**: each job attempt gets `CF_LOOKUP_JOB_TIMEOUT` (default 90s) instead of the worker's generic 30s, since one lookup makes several sequential MCP calls.
- **Retry policy**: MCP failures become `CFLookupError` with a category, taken from the typed client errors first (`MCPHTTPStatusError`, `MCPToolError`, `MCPProtocolError`) and only then from the message. Transient (`timeout`, `network`, `session`, `server`, `protocol`, `unknown`) are requeued with backoff 15s, 30s, 60s, 60s, up to 5 attempts (`cfLookupMaxAttempts`, overrides a smaller `max_retries` in the payload). HTTP 408/429/5xx, 404 (unknown session), JSON-RPC errors other than -32601/-32602 and unreadable bodies are transient. Permanent (`authorization` = 401/403, `validation`, `tool` = JSON-RPC -32601/-32602 from `equipments_by_address`) go straight to the DLQ as non-retryable. "No health services found" is a success, not an error.
- **Logs**: `CF lookup failed` is a WARN per attempt (with `attempt`, `max_attempts`, `permanent`); only `job moved to DLQ` is an ERROR. Errors and logs carry neither the address nor `address_hash` (an unkeyed SHA-256, recoverable by dictionary; it only lives in `cf_lookups.address_hash` to detect address changes): correlate by masked CPF and `job_id`. `CFLookupError.Error()` carries only the category and the code (JSON-RPC code or HTTP status), never the text returned by the MCP server (which may echo the address); log failures with `services.CFLookupErrorFields(err)` (`error`, `error_type`, `error_code`).

### Performance-Critical Paths
- **GetCitizenData**: Uses batched Redis operations via `getBatchedSelfDeclaredData()`
- **UpdateSelfDeclared***: Field-specific queries vs full citizen data retrieval
- **Sync Workers**: Process background queues with optimized timing

### E2E suite (`tests/e2e`)
- **Where it runs**: the PR Quality Gate job `e2e` (`scripts/run_e2e_local.sh`: builds `cmd/api` and `cmd/sync`, starts them with `env -i` and no provider, MongoDB and Redis as service containers, runs the suite as the citizen and as the admin service account with `E2E_REQUIRE_AUTH=true` and fails on any `--- SKIP`) and the staging deploy (`deploy-staging.yaml`, step `Run E2E Tests Against Preview`, against the blue-green preview). `go test ./...` skips it without `TEST_BASE_URL`.
- **Contract**: requests and responses use `internal/models`; a route or body that changes breaks the PR that changes it. A call that must succeed never accepts 404 or a validation 400.
- **Skips**: without `TEST_BASE_URL` everything skips; with it and without credentials or `TEST_CPF` only the authenticated tests skip (the deploy keeps promoting, with the annotation `E2E authenticated tests skipped`); `E2E_REQUIRE_AUTH=true` makes a missing setting fail. `PUT /citizen/{cpf}/phone` sends the OTP by WhatsApp/SMS, so it runs only with `TEST_ALLOW_OTP_DISPATCH=true` (set by the local script, never against a deployed API).
- **Data**: `TEST_CPF` must be a demonstration citizen (the environments hold real data); the only phone written is `5521900000001` (no operator allocates `9 0xxx-xxxx`), left opted out; the self-declared address and e-mail are declared again as they were (the API cannot remove them). Details in `tests/e2e/README.md`.
- **Known limit**: the API answers a write from Redis and a pool of sync workers persists it, in no fixed order, so two writes to the same self-declared value within milliseconds can end with the older one; the suite pauses (`syncSettleTime`) before it restores the citizen.

### Testing Dependencies
- **MongoDB**: Requires running instance (use `just start-deps`)
- **Redis**: Required for caching and queue operations
- **Authentication**: Test script needs Keycloak credentials for protected endpoints

### Code Organization
- **Single Responsibility**: Separate API and sync binaries
- **Domain Separation**: Citizen, phone, beta groups have dedicated handlers
- **Performance First**: Batching, connection pooling, caching at every layer
- **Monitoring Built-in**: Connection pool monitoring, health checks, metrics

## Development Guidelines

### NO MOCKING POLICY
**CRITICAL**: Never mock any behavior of the API. All implementations must be real and functional. If functionality is not yet implemented, use `NotImplementedError` exceptions rather than fake/mock implementations. This ensures the API behaves authentically and prevents false positive testing.

### TESTING INTEGRITY RULES
**CRITICAL TESTING PRINCIPLES - NEVER VIOLATE THESE**:

1. **NO SILENT FAILURES**: Never use `except: pass` or similar patterns that hide test failures
2. **NO 500 ACCEPTANCE**: Never accept 500 status codes as "passing" - they indicate server errors that must be fixed
3. **FIX THE CODE, NOT THE TEST**: If a test fails, fix the underlying code/configuration, don't make the test more permissive
4. **NEVER REMOVE TESTS**: Removing failing tests is worse than having them fail - fix them instead
5. **PROPER TEST ISOLATION**: Set up proper test fixtures and mocks that don't break the system under test
6. **MEANINGFUL ASSERTIONS**: Every test must have specific, meaningful assertions that verify correct behavior
7. **NO FALSE POSITIVES**: Tests that pass for the wrong reasons are worse than failing tests
8. **COMPLETE TEST SETUP**: If testing authenticated endpoints, set up proper authentication - don't skip the test

### Git Workflow
This project follows a structured git workflow:

#### Branch Structure
- **main**: Production-ready code only
- **staging**: Integration testing and pre-production  
- **feature branches**: Active development work with meaningful names

#### Branch Naming Convention
- **feat/**: New features (e.g., `feat/avatar-system`, `feat/phone-validation`)
- **fix/**: Bug fixes (e.g., `fix/auth-middleware`, `fix/memory-leak`)
- **docs/**: Documentation updates (e.g., `docs/api-specification`)
- **refactor/**: Code refactoring (e.g., `refactor/cache-layer`)
- **test/**: Test improvements (e.g., `test/integration-coverage`)

#### Development Rules
1. Always create a new feature branch from **staging** for new work
2. Use descriptive branch names with appropriate prefixes
3. Test every batch of implemented tasks before committing
4. Never push commits directly - create PRs for code review
5. Write descriptive commit messages with proper attribution:
   ```
   feat: implement Netflix-style avatar system
   
   - Add avatar CRUD operations with caching
   - Implement user avatar selection endpoints
   - Add background cleanup for orphaned references
   
   🤖 Generated with [Claude Code](https://claude.ai/code)
   
   Co-Authored-By: Claude <noreply@anthropic.com>
   ```

#### Testing Before Commits
- Run `just lint` to ensure code quality
- Run `just build` to verify compilation
- Test with `just run` and `just run-sync` to verify services start
- **CRITICAL**: Run `./scripts/test_api.sh <CPF> --auto-token --skip-phone` and ensure ALL tests pass
- Verify health endpoints still respond
- **CRITICAL**: Never commit with failing tests - fix them instead

#### Test Development Rules (test_api.sh Focus)
- **NO SKIPPING TESTS**: When `test_api.sh` tests fail, they must be fixed, not skipped or commented out
- **ALL TESTS MUST PASS**: The test script must show "🎉 All tests passed!" before committing
- **ADD TESTS FOR NEW FEATURES**: When implementing new endpoints, add corresponding test cases to `test_api.sh`
- **FIX UNDERLYING ISSUES**: If tests fail, debug and fix the API code, don't modify test expectations
- **PROPER ERROR HANDLING**: Ensure test script correctly validates both success and error scenarios
- **COMPREHENSIVE COVERAGE**: New features must have test cases covering success, validation errors, and edge cases
- **AUTHENTICATION TESTING**: Protected endpoints must be tested with proper JWT tokens via `--auto-token`
- **RESPONSE VALIDATION**: Tests must verify response structure, status codes, and data integrity

#### Documentation Maintenance Rules
- **CRITICAL**: Always keep documentation up to date when making code changes
- Update OpenAPI specification (`docs/`) when adding/modifying endpoints
- Update README.md when changing setup, configuration, or usage instructions
- Update CLAUDE.md when adding new development patterns or architectural changes
- Document complex business logic and performance considerations
- Include examples in API documentation for new endpoints

#### Code Quality Standards
- Follow Go best practices and idiomatic patterns
- Use proper error handling with meaningful error messages
- Implement comprehensive logging with appropriate levels
- Add metrics and observability for new features
- Ensure thread safety for concurrent operations
- Write clear, self-documenting code with minimal comments