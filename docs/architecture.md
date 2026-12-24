# Architecture

Hail is an event-driven system written in Go, with a React front end. Trip events in NATS JetStream are the source of truth, and separate services build the live view and the ride history from them.

## Services

| Service | Role |
|---|---|
| `web` | Serves the rider app and the presenter console. |
| `trip-service` | Accepts ride commands and is the only writer of trip events. Issues signed quotes. |
| `pricing` | Prices a trip. Runs as v1 and v2 with different formulas. |
| `dispatch` | Finds a driver for each new ride by calling `matching`. |
| `matching` | Picks the best driver. Runs as three v1 replicas and one v2. |
| `payment` | Captures payment when a trip completes. |
| `query-service` | Keeps the live view of cars and trips and streams it to browsers. |
| `history-service` | Stores past rides in Postgres. |
| `places` | Searches San Francisco addresses and places. |
| `join` | Creates guest riders from the QR code and removes them afterwards. |
| `ops-api` | Runs scenarios, reset, end session and preflight checks for the console. |
| `driver-simulator` | Drives the fleet: 20 cars, growing to at most 120 when guests book. |
| `rider-simulator` | Keeps 7 to 9 simulated trips active. |
| `tiles` | Caches map tiles, fonts and sprites inside the cluster. |
| `rogue` | The attacker used by the security scenarios. |
| `payment-provider`, `exfil-sink` | Stand-ins for the outside world. |

Supporting parts are NATS, Postgres, Keycloak for sign-in, and OSRM for road routes.

## Namespaces

| Namespace | In the mesh | Contents |
|---|---|---|
| `rideshare` | Yes, with a waypoint | Application services, simulators and the ingress. |
| `rideshare-infra` | Yes, layer 4 only | NATS, Postgres, Keycloak, OSRM and tiles. |
| `kgateway-system` | Yes | The kgateway control plane. |
| `egress` | Yes, with an egress waypoint | The only way out to external hosts. |
| `rogue` | Yes | The attacker. |
| `external` | No | The outside-world stand-ins. |
| `observability` | Yes | Prometheus, Jaeger and Kiali. |

## Traffic paths

- **Browser to service:** the browser reaches kgateway, which checks the token, then the request passes through the waypoint to the service. Browser traffic gets the same policy as traffic inside the cluster.
- **Service to service:** HTTP goes through ztunnel and the waypoint.
- **Service to infrastructure:** NATS, Postgres, OSRM and Keycloak are reached through ztunnel, with mutual TLS and rules based on workload identity.
- **Payment to the outside:** `payment` calls the provider over plain HTTP, and the egress waypoint adds TLS.

Tokens are checked in one place, kgateway. It also removes any rider headers a client sends and sets its own, so services trust those headers and never read tokens.

## Public paths

Everything is served from one address.

| Path | Goes to | Access |
|---|---|---|
| `/` | `web` | Public |
| `/auth/*` | Keycloak | Public |
| `/tiles/*` | `tiles` | Public |
| `/api/join/*`, except the two below | `join` | Needs a valid join code |
| `/api/join/me` | `join` | Signed-in riders |
| `/api/trips/*`, `/api/query/*`, `/api/history/*`, `/api/places/*`, `/api/route/*` | The matching service | Signed-in riders |
| `/api/join/code`, `/api/ops/*`, `/api/query/ops/*` | `join`, `ops-api`, `query-service` | Presenters only |

## Mesh findings

The early experiments behind these choices, with the exact versions tested, are in [spike-results.md](spike-results.md).
