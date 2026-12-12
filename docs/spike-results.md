# Spike results

Verification spike run against the pinned OSS versions in `deploy/platform/versions.env` on a disposable `hail-spike` kind cluster. Confirms the platform mechanisms the application design builds on before any application code is written.

## Versions (final pins)

| Component | Version |
|---|---|
| Istio | 1.32.1 (ambient profile) |
| kgateway | v2.5.2 |
| Gateway API CRDs | v1.7.0 (standard + experimental channel) |
| NATS chart | 2.15.3 (pinned, not exercised by the spike: first used by the application) |
| Postgres | 19.0-alpine (pinned, not exercised by the spike: first used by the application) |
| Keycloak | 26.8.2 |
| Jaeger | v2.23.0 |
| kind node image | kindest/node:v1.37.0 |
| ko (build tool) | v0.19.1 |
| Solo Enterprise for kgateway | 2.4.2 (latest; lags OSS kgateway v2.5.2, see Gotchas) |

Not pinned in `versions.env`, so not reproducible by version number: the `ko` build tool's base image (`cgr.dev/chainguard/static:latest`, floating tag, used only to build the `relay` spike image) and the `kind`/`helm` CLI versions used to drive the cluster (host tools, not cluster content).

## Spike items

| # | Item | Verdict | Resource kinds that worked | Notes |
|---|---|---|---|---|
| 1 | kgateway honours `istio.io/ingress-use-waypoint` | PASS | kgateway Helm value `waypoint.enabled=true` (sets `KGW_INGRESS_USE_WAYPOINTS`) | Needed; without it kgateway's Envoy resolves backends via EDS straight to pod IPs, bypassing the waypoint entirely. With it on, kgateway collapses the backend cluster to the Service ClusterIP for `ingress-use-waypoint=true` backends, which matches ambient's default `istio.io/waypoint-for: service` scope. No `waypoint-for: all` workaround needed. |
| 2 | OSS kgateway JWT validation, `role` checks, claim-to-header, header stripping | PASS | `GatewayExtension` (JWT provider, remote JWKS), `TrafficPolicy` (`jwtAuth` + `rbac.policy`), attached to `HTTPRoute` rules via `ExtensionRef` | kgateway-native, no waypoint `RequestAuthentication` fallback needed. `forwardToken: false` (default) strips the inbound `Authorization` header. CEL array-claim membership must be `'x' in claim`, not `claim.contains('x')` (the latter silently evaluates to no match). |
| 3 | Waypoint fault injection on `matching` | PASS | `VirtualService` (abort + delay) | Works as designed. |
| 4 | Waypoint retries + per-try timeout, outlier detection | PASS | `HTTPRoute` `retry` (experimental channel, GAMMA `parentRefs.kind: Service`), `DestinationRule` (outlier detection) | Split across two APIs: retries are HTTPRoute-native, outlier ejection needs a DestinationRule. Retries alone do not eject a bad backend (it keeps ~1/3 share); outlier detection is what removes it from rotation. Per-try timeout (`timeouts.backendRequest`) is confirmed to produce Envoy's `perTryTimeout`, but not exercised against a live slow backend. `retryOn: "5xx,reset"` is unverified: HTTPRoute retry has no connection-reset condition (status-code list only); untested, a follow-up for the full application. |
| 5 | HTTPRoute `RequestMirror` at the waypoint | PASS | `HTTPRoute` (`RequestMirror` filter) | Works as designed; client-visible response unaffected by the mirror. |
| 6 | Egress waypoint: ServiceEntry DNS via ztunnel, TLS origination, AuthorizationPolicy; NetworkPolicy enforcement | PASS | `ServiceEntry`, `DestinationRule` (TLS origination), `AuthorizationPolicy` (source identity), `NetworkPolicy` | ztunnel's DNS proxy and IP auto-allocation are on by default in ambient; no extra `meshConfig` flags needed. kindnetd (kind's default CNI) enforces NetworkPolicy natively; **kind only, not verified on a managed cluster's CNI** (the CNI's NetworkPolicy support has to be checked per cluster). Ztunnel passthrough from an ambient pod to a non-ambient destination preserves the source pod's own IP (does not re-originate from ztunnel's address). |
| 7 | Lock-down policy set: full E2E suite passes, NATS keeps quorum | deferred | - | Out of scope for the spike; deferred to the full-suite verification once the lock-down policies are applied to the whole application. |
| 8 | Enterprise profile: per-`sub` rate limiting (Solo Enterprise for kgateway) | SKIP | - | Opt-in: needs `SOLO_LICENSE_KEY` and `SPIKE_ENTERPRISE=1`. Neither was set, so `check-08-ratelimit.sh` exited before touching the cluster. Manifest and check body were written best-effort against the public docs (`RateLimitConfig`, a separate enterprise control plane and GatewayClass) but are untested. A licensed run installs the enterprise control plane into its own `spike-enterprise-cp` namespace and replaces the OSS `kgateway-crds` chart release in `kgateway-system` one-way (recover with `make spike-down spike-up`) (OSS v2.5.2 -> enterprise's CRD set); this is expected, not a bug, given the version skew below. |
| 9 | Mesh OTel tracing: waypoint + kgateway spans reach Jaeger, one ride reads as one trace, unsampled flag honoured, Kiali finds traces for waypoint-fronted services | PASS, with one part unverified | `Telemetry` (mesh-wide, 100% sampling) + `meshConfig.extensionProviders` (OTLP), kgateway's own tracing `ListenerPolicy` pointed at the same OTLP endpoint | A single synthetic hop chain built for this check (kgateway -> waypoint -> relay -> waypoint -> echo, not a real ride-hailing request path) produces one trace with spans from both kgateway and the waypoint. An unsampled (`00`) `traceparent` flag is honoured end to end: no trace appears in Jaeger, confirmed against a negative control that the earlier sampled trace is still there. **Not tested: Kiali finding traces for waypoint-fronted services** (no Kiali in this spike's cluster) and a real multi-service ride trace (the spike has no ride-hailing services). Both are deferred until Kiali and the application services are installed. |
| 10 | Keycloak: direct grant works for Admin-API-created users | PASS | Keycloak Admin REST API (`POST /admin/realms/.../users`), direct grant token endpoint | Needs the `kc-admin-api` client scope in addition to the `realm-management` `manage-users` role (missing the scope gives 401, easy to misread as a role problem). Needs `declarative-user-profile` with `unmanagedAttributePolicy: ADMIN_EDIT` for the custom `guest` attribute to be accepted. Set `emailVerified: true` and `requiredActions: []` at creation or Keycloak attaches required actions that block direct grant. |

## Topology and JWT layer

- **Topology: main.** Both gate items (1, 2) passed with kgateway's own capabilities (`waypoint.enabled` for ingress, native JWT/RBAC) plus the Istio ambient waypoint's default configuration. The fallback topology (ingress bypassing the waypoint, kgateway as the sole L7 enforcement point) was not needed.
- **JWT layer: kgateway-native.** `GatewayExtension` + `TrafficPolicy` (`jwtAuth`, `rbac`), not the waypoint `RequestAuthentication` fallback.

## Gotchas for the application build

- Attaching an `HTTPRoute` to a Service changes `destination_service_name` in waypoint telemetry to the backend Service's name; use `destination_canonical_service` when a route targets a versioned backend (e.g. `pricing` routed to `pricing-v1`/`pricing-v2`).
- A `VirtualService` on a host is silently ignored once a Gateway API `HTTPRoute` attaches to that same host. Do not mix the two APIs on one host.
- Ztunnel passthrough from an ambient pod to a non-ambient destination preserves the original pod's source IP; it does not re-originate with ztunnel's own address. Destination-side NetworkPolicy scoped by source namespace/pod label still works.
- kgateway's `waypoint.enabled=true` Helm value (`KGW_INGRESS_USE_WAYPOINTS`) is required for `ingress-use-waypoint` to actually route kgateway traffic onto the waypoint; the annotation alone is not enough for a non-Istio-native gateway.
- CEL array-claim membership in kgateway `TrafficPolicy` RBAC: use `'x' in claim`, not `claim.contains('x')` (the latter fails closed with no error).
- Outlier detection (DestinationRule) is required alongside retries (HTTPRoute) to actually eject a bad backend; retries alone reduce client-visible failures but leave the bad backend receiving traffic.
- Keycloak 26: `kc-admin-api` client scope (in addition to `manage-users`), `unmanagedAttributePolicy: ADMIN_EDIT` for custom attributes, and `emailVerified`/`requiredActions` set explicitly at user creation.
- Solo Enterprise for kgateway installs as a separate control plane alongside OSS kgateway (distinct GatewayClass controller names), but its CRD chart install is a one-way replacement of the OSS `kgateway-crds` release in `kgateway-system`.

## OSS vs enterprise-only scenarios

Rate limiting is an enterprise-only scenario for this demo; the others run on OSS:

| Scenario | OSS | Notes |
|---|---|---|
| Rate limiting | Enterprise only | The OSS profile has no rate limiting. Only the enterprise path was written (item 8), and it SKIPs without a license, so rate limiting is unverified in this spike. |
| Zero-trust, pricing canary, identity routing, dispatch mirror, fault injection, resilience, egress control, replay read model | OSS | All mechanisms behind these scenarios (items 1-6, 9, 10) passed on OSS; no enterprise variant required. |

## How to reproduce

```
make spike-down
make spike-up
make spike-workloads
make spike-check
```

`spike-check` runs `check-01` through `check-06`, `check-08` (SKIP unless `SOLO_LICENSE_KEY` and `SPIKE_ENTERPRISE=1` are set), `check-09`, `check-10`, `check-platform` and `check-workloads`. Expected result: 54 PASS, 0 FAIL, 1 SKIP, exit 0.
