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
| `make e2e-load` | Fills the session with guests who each book a ride. |
| `make soak` | Watches a running install for an hour. |
| `make e2e-offline` | Runs `make up` and both end-to-end suites with the kind cluster cut off from the internet. |

After a code change, run `make images && make up`. `make up` stops if the images are older than the source. Never run `make e2e` and `make e2e-ui` at the same time, because they book rides as the same riders.

> [!CAUTION]
> Never upload `web/e2e/test-results`. Its traces can contain a password.

## Settings

| Variable | Default | Purpose |
|---|---|---|
| `CLUSTER_NAME` | `hail` | Name of the kind cluster. |
| `KIND_EXPERIMENTAL_PROVIDER` | detected | Set to `podman` to force Podman. |
| `HAIL_VERSION` | none | Published version for `make up` to install, such as `v0.1.0`, instead of the images from `make images`. |
| `SEED_TIME_ZONE` | the computer's time zone | Time zone for the sample ride history. |

### Another cluster

`make e2e`, `make e2e-ui`, `make e2e-lockdown`, `make e2e-load`, `make soak` and `make reset` also run against an install elsewhere. Each one first prints the context and the public address, and stops if kubectl does not know the context. `make up` and `make down` work on the kind cluster only.

| Variable | Default | Purpose |
|---|---|---|
| `KUBE_CONTEXT` | `kind-$CLUSTER_NAME` | kubectl context of the cluster. |
| `PUBLIC_URL` | `http://localhost:8080` | Public address of Hail. An `https` address needs a certificate the computer trusts. |
| `APP_NS` | `rideshare` | Namespace of the Helm release. |
| `INFRA_NS` | `rideshare-infra` | Namespace of Keycloak and NATS. |
| `JAEGER_URL` | `http://localhost:8082` | Jaeger query API for the trace check. Set it to empty to skip the check. |

Set `KUBE_CONTEXT` and `PUBLIC_URL` together, so that both name the same install:

```bash
make e2e KUBE_CONTEXT=my-cluster PUBLIC_URL=https://hail.example.com JAEGER_URL=
```

`make e2e` also checks that the Keycloak admin console and the master realm can't be reached at the public address, with paths such as `/auth/realms/hail/../master`. The laptop exposes the console, so there `TestKeycloakAdminHidden` is skipped. Run it against a cloud install after every kgateway upgrade, because the check depends on how the gateway cleans up paths:

```bash
KUBE_CONTEXT=my-cluster PUBLIC_URL=https://hail.example.com go test -tags e2e ./test/e2e -run '^TestKeycloakAdminHidden$' -count=1 -v
```

## Load, soak and offline checks

`make e2e-load` has 100 guests join and book at the same moment, waits up to 30 minutes for every ride to end, and then ends the session, which deletes every guest and resets the demo. Set `HAIL_GUEST_LOAD` for fewer guests. Don't run it with another suite or while an audience is using the install.

`make soak` needs `jq` and changes nothing. It takes a sample every minute and fails on a restarted pod, 5 minutes without a completed trip, a red preflight check, two failed samples in a row, or a pod whose memory in the last 10 minutes is more than 20% above minutes 10 to 20. It prints where it keeps the samples, and `hack/soak.sh verdict FILE` judges them again. Keep the computer awake for the whole run, for example with `caffeinate -i make soak` on macOS.

| Variable | Default | Purpose |
|---|---|---|
| `SOAK_MINUTES` | `60` | Length of the soak. Runs under 30 minutes skip the memory check. |
| `SOAK_FILE` | a new file in the temporary folder | Where the samples go. |
| `SOAK_NAMESPACES` | `$APP_NS $INFRA_NS egress external rogue` | Namespaces whose pods are watched. |

`make e2e-offline` works on the kind cluster only and needs a finished `make up` with a warm tile cache. It lifts the block when it ends, also after a failure. If it was killed outright, run `hack/offline-check.sh unblock`.

## Local addresses

| Address | What it is |
|---|---|
| http://localhost:8080 | Hail |
| http://localhost:8080/auth/admin | Keycloak admin console, user `admin`. Only `make up` exposes it. |
| http://localhost:8081/kiali | Kiali |
| http://localhost:8082 | Jaeger |

`make up` prints the command that reads the Keycloak admin password.

## Passwords and upgrades

The chart generates the Keycloak signing key and the passwords of the built-in users on first install and keeps them on upgrade. They are in the Secret `keycloak-credentials` in `rideshare-infra`. Only `make up` uses fixed passwords, from `deploy/platform/local-values.yaml`.

This reads the password of `demo-rider-1`, `demo-rider-2` and `ops` on any install:

```bash
kubectl -n rideshare-infra get secret keycloak-credentials -o jsonpath='{.data.FIXTURE_PASSWORD}' | base64 -d
```

> [!WARNING]
> `helm get manifest hail` and `helm get all hail` print every generated password and key, the signing key included, in base64. Don't share their output, and treat access to the Secrets in `rideshare` as access to all of them.

Keycloak imports the realm only once. After each `helm upgrade` or `helm rollback`, a Job updates the display name, the login theme and the public address of `hail-web`, and leaves everything else in the realm alone. Rolling back to chart `0.1.0` does not run it. For any other change to `deploy/chart/templates/keycloak-realm.yaml`, run `make down && make images && make up`.

`helm upgrade` fails if you set a different `keycloak.testPasswords` value, because Keycloak would keep the old password. It also fails on an install from before generated credentials: delete that install and start again.

## Releases

CI publishes images and a chart for every commit on `main`, tagged `sha-` and the first 12 digits of the commit. To release a version, wait until `ci` has passed on the latest `main` commit, then run the `release` workflow with the part of the version to raise:

```bash
gh workflow run release.yml --ref main -f bump_type=patch
```

It pushes the next `v*` tag and starts `ci` on it, which tests again, publishes the images and the chart, and creates the GitHub release. The release appears only when everything else is published.

| What happened | What to do |
|---|---|
| `release` or `ci` failed after the tag was pushed, and `main` has not moved | Run `release` again. It finishes that version and ignores `bump_type`. |
| The same, but `main` has newer commits | Run `ci` on the tag, such as `gh workflow run ci.yml --ref v0.1.1`. |
| `ci` can't pass on the tag, because the code needs a fix | Fix it on `main` and run `release` again. That version is skipped. |

After a release, put the new version in `README.md` and `docs/cloud-install.md`.

`ci` refuses a tag that already has a GitHub release, so a published version never changes.
