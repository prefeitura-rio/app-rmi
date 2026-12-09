# E2E Tests

End-to-end tests for the RMI API. The same suite runs in two places:

- **PR Quality Gate** (job `E2E (local API)`): builds the API and the sync worker from the PR, starts them on a real MongoDB and a real Redis and runs the suite whole, with no test skipped (`scripts/run_e2e_local.sh`). This is what keeps the suite in step with the API: a route or a body that changes breaks the PR that changes it.
- **Staging deploy** (`.github/workflows/deploy-staging.yaml`, step `Run E2E Tests Against Preview`): runs against the blue-green preview before `Promote to Stable`.

The requests and the responses use the models of `internal/models`, so a field renamed there breaks the build of the suite instead of drifting silently.

## Test Coverage

### Health and authentication (`health_test.go`, `auth_test.go`)
- **TestHealth**: `GET /health` answers 200 with `status: true`.
- **TestProtectedRoutesRequireToken**: citizen and phone routes refuse a request with no token or a malformed one (401, or 403 behind the gateway) and change nothing. Needs no credential, so it runs in the deploy even while the `TEST_*` secrets do not exist.

### Citizen data (`citizen_test.go`)
- **TestCitizenDataWorkflow**
  - `GET /citizen/{cpf}`
  - `PUT /citizen/{cpf}/address` (`logradouro`, `numero`, `bairro`, `municipio`, `estado`, `cep` required; `complemento` and `tipo_logradouro` optional), read back, the same address again is a 409
  - `PUT /citizen/{cpf}/email` (`valor`), read back, the same e-mail again is a 409
  - declares again the address and the e-mail the citizen had declared before the test

### Phone (`phone_test.go`)
- **TestPhoneOptInOptOut**, on the synthetic phone `5521900000001`
  - `GET /config/channels` and `GET /config/opt-out-reasons` (the codes the next calls use)
  - `POST /phone/{phone}/opt-in` (`cpf`, `channel`) and again (`already_opted_in`)
  - `GET /phone/{phone}/citizen` (CPF comes masked) and `GET /phone/{phone}/status` (`opted_out: false`)
  - `PUT /citizen/{cpf}/phone` (`ddi`, `ddd`, `valor`), only with `TEST_ALLOW_OTP_DISPATCH=true` (see below)
  - `POST /phone/{phone}/opt-out` (`channel`, `reason`) and `GET /phone/{phone}/status` (`opted_out: true`)

## Test Data

The environments have real data, so the suite touches only:

- **`TEST_CPF`**: a **demonstration citizen** that already exists in the environment (the route answers 404 for a CPF that is not a citizen). Never a real person. The suite declares an address and an e-mail for it. The API has no way to remove a self-declared value, so the suite declares again the ones the citizen had declared before; when there were none, the ones from the last run stay.
- **`5521900000001`** (`syntheticPhone`): DDI 55, DDD 21, `9 0000-0001`. Mobile numbers only exist for the prefixes 96 to 99, so the number belongs to no one. It is fixed on purpose: every run opts it in and out again on the same mapping, instead of leaving a new mapping per deploy. The suite ends with it opted out, also when a step fails.
- **`PUT /citizen/{cpf}/phone` sends the verification code by WhatsApp or SMS**, and nothing may reach a provider from a deployed environment. That subtest only runs with `TEST_ALLOW_OTP_DISPATCH=true`, which `scripts/run_e2e_local.sh` sets (its API has the providers off); without it the subtest is skipped. Its verification record expires by itself (TTL index of `phone_verifications`).

## Environment Variables

### Required for all tests
- `TEST_BASE_URL`: Base URL of the API (e.g., `http://localhost:8080/v1` through a port-forward to the preview). Without it every test is skipped, which is how `go test ./...` of the PR Quality Gate runs this package.

### Required for authenticated tests
Option 1: Direct token
- `TEST_BEARER_TOKEN`: Pre-generated JWT token

Option 2: Keycloak authentication (recommended)
- `TEST_KEYCLOAK_URL`: Keycloak server URL
- `TEST_KEYCLOAK_REALM`: Keycloak realm name
- `TEST_KEYCLOAK_CLIENT_ID`: Client ID for authentication
- `TEST_KEYCLOAK_CLIENT_SECRET`: client secret of a service account (`client_credentials`). Required on Identidade Carioca v2 (staging client `rmi-tests`, which has `rmi-admin`); when set, `TEST_USERNAME`/`TEST_PASSWORD` are ignored
- `TEST_USERNAME`: Test user username (password grant, legacy v1 only)
- `TEST_PASSWORD`: Test user password (password grant, legacy v1 only)

And, for both options:
- `TEST_CPF`: the demonstration CPF of the tests (see Test Data)

Without credentials or `TEST_CPF` the authenticated tests are **skipped, without failing** (the deploy keeps promoting), and the run prints the annotation `E2E authenticated tests skipped`.

### Optional
- `E2E_REQUIRE_AUTH=true`: a missing setting fails the test instead of skipping it. The PR Quality Gate sets it.
- `TEST_ALLOW_OTP_DISPATCH=true`: also calls `PUT /citizen/{cpf}/phone`. Only against an API whose providers are off.

## Running Tests

### Local API (recommended)
```bash
just start-deps       # MongoDB and Redis
just test-e2e-local   # or ./scripts/run_e2e_local.sh
```
It builds the API and the sync worker, starts them with an explicit environment (no provider), mints the unsigned JWTs the local API accepts (it does not verify signatures; Istio does) and runs the suite as the citizen of the CPF and as the admin service account (`rmi-admin`), failing if any test is skipped. Settings: `E2E_MONGODB_URI`, `E2E_MONGODB_DATABASE` (default `rmi_e2e`), `E2E_REDIS_URI`, `E2E_PORT`, `E2E_CPF`.

### A deployed environment
```bash
export TEST_BASE_URL="http://localhost:8080/v1"
export TEST_KEYCLOAK_URL="https://keycloak.example.com"
export TEST_KEYCLOAK_REALM="rmi"
export TEST_KEYCLOAK_CLIENT_ID="rmi-tests"
export TEST_KEYCLOAK_CLIENT_SECRET="..."
export TEST_CPF="<demonstration CPF>"

go test -v ./tests/e2e/... -timeout 15m
```

### CI/CD (GitHub Actions)
The deploy-staging workflow runs the suite against the preview service after the deployment (push to main), with the GitHub secrets `TEST_*` and a 15-minute timeout. Creating those secrets is not part of the code: until they exist the authenticated tests skip and only `TestHealth` and `TestProtectedRoutesRequireToken` run.

## Test Design Principles

1. **No Mocking**: All tests hit real API endpoints
2. **Current contract**: bodies and responses are the models of `internal/models`; no call of the suite answers 404 or a validation 400, and a test never accepts one on a call that must succeed
3. **Repeatable**: values that must differ between runs carry a timestamp; the phone is fixed and left opted out; the address and the e-mail are declared again as they were
4. **Real data stays safe**: only demonstration data is written, no personal data goes to a log or a failure message
5. **No silent skip where it counts**: `E2E_REQUIRE_AUTH=true` turns a skip into a failure
6. **Timeout Protection**: 30-second timeouts for individual requests, 15-minute total

## Adding New Tests

When adding new E2E tests:
1. Create a new `*_test.go` file in `tests/e2e/`
2. Use the `e2e_test` package
3. Reuse helper functions of `helpers_test.go`: `authedClient()`, `getBaseURL()`, `newAPIClient()`, `expectStatus()`
4. Build bodies with the models of `internal/models`
5. Use unique identifiers (timestamps) for values that cannot repeat, and undo what the test writes
6. Add documentation to this README
