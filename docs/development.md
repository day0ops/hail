# Development

## Repo layout

| Path | Contents |
|---|---|
| `services/` | One folder per Go service. |
| `pkg/` | Shared Go packages: events, NATS, HTTP, geography and routing. |
| `web/` | The rider app and console, in React and TypeScript. |
| `deploy/chart/` | The Helm chart. |
| `deploy/scenarios/` | One folder per scenario, with its steps and YAML. |
| `deploy/platform/` | Pinned versions of Istio, kgateway and everything else. |
| `images/` | The road routing and address search data images. |
| `hack/` | Install and maintenance scripts. |
| `test/e2e/` | End-to-end tests against a running cluster. |

## Commands

| Command | What it does |
|---|---|
| `make images` | Builds every image and loads it into the kind cluster. |
| `make up` | Installs or upgrades everything in the kind cluster. |
| `make down` | Deletes the kind cluster. |
| `make reset` | Does the same as **Reset** in the console. |
| `make test` | Runs the Go and web unit tests. |
| `make test-integration` | Runs the tests that need NATS and Postgres in containers. |
| `make lint` | Runs golangci-lint, ESLint and the TypeScript checks. |
| `make e2e` | Runs the API tests against the running cluster. |
| `make e2e-ui` | Runs the browser tests against the running cluster. |
| `make e2e-lockdown` | Runs both end-to-end suites with zero-trust applied. |

After a code change, run `make images && make up`. Never run `make e2e` and `make e2e-ui` at the same time, because they book rides as the same riders.

> [!CAUTION]
> Never upload `web/e2e/test-results`. Its traces can contain a password.

## Settings

| Variable | Default | Purpose |
|---|---|---|
| `CLUSTER_NAME` | `hail` | Name of the kind cluster. |
| `KIND_EXPERIMENTAL_PROVIDER` | detected | Set to `podman` to force Podman. |
| `SEED_TIME_ZONE` | the computer's time zone | Time zone for the sample ride history. |

## Local addresses

| Address | What it is |
|---|---|
| http://localhost:8080 | Hail |
| http://localhost:8080/auth/admin | Keycloak admin console, user `admin` |
| http://localhost:8081/kiali | Kiali |
| http://localhost:8082 | Jaeger |

`make up` prints the command that reads the Keycloak admin password.
