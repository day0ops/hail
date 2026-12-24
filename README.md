<div align="center">

# Hail

*A living ride-hailing demo: a simulated San Francisco fleet, a rider app and a presenter console, built to show what Istio ambient mesh does for a real microservice system.*

[![ci](https://github.com/day0ops/hail/actions/workflows/ci.yml/badge.svg)](https://github.com/day0ops/hail/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/day0ops/hail)](https://github.com/day0ops/hail/releases)
[![go version](https://img.shields.io/github/go-mod/go-version/day0ops/hail)](go.mod)
[![license](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

</div>

## What is it

Hail runs a small ride-hailing company in real time. Simulated riders book trips, drivers follow real San Francisco streets to pick them up, and people in the audience can join from their own phones by scanning a QR code.

The presenter console shows the whole city live and runs the scenarios. Each one applies real mesh policy or breaks something on purpose, shows the YAML it applied, and shows the effect as it happens. Calls between services have no retries, mTLS or caller checks in the code: the mesh does all of it.

![The presenter console during a pricing canary](docs/images/console.png)

Riders get an app of their own, on desktop and phone, in light and dark themes.

![A rider on the way to the Ferry Building](docs/images/rider.png)

## What it shows

| Scenario | What the audience sees |
|---|---|
| Zero-trust lock-down | A rogue pod reads and changes other people's rides, then every attack is blocked while rides keep flowing. |
| Pricing canary | Fares move to a new pricing version in steps. |
| Identity routing | Beta riders get the new pricing, everyone else keeps the old one. |
| Dispatch mirror | A new matcher runs on live traffic without affecting a single ride. |
| Fault injection | Matching fails, then slows down, with no code change. |
| Resilience | One broken replica hurts a third of matches until retries and ejection fix it. |
| Egress control | Rider data leaks out, then only payments can leave the cluster. |
| Replay read model | The live view is destroyed and rebuilt from the event stream. |

[More about the scenarios](docs/scenarios.md)

## Getting started

You need [Go](https://go.dev/dl/), [Node.js](https://nodejs.org), [Helm](https://helm.sh/docs/intro/install/), [kubectl](https://kubernetes.io/docs/tasks/tools/), [kind](https://kind.sigs.k8s.io/) and either Docker or Podman. Clone the repository with git: the images can't be built from a source archive.

```bash
make images   # build the images and load them into a kind cluster
make up       # install the mesh, the gateway and Hail
```

To install a published release without building anything, run `HAIL_VERSION=v0.1.0 make up` instead of both. That does not need Go or Node.js.

`make up` prints the demo logins when it finishes. Then open:

| Address | What it is | Sign in as |
|---|---|---|
| http://localhost:8080 | Rider app | `demo-rider-1` or `demo-rider-2` |
| http://localhost:8080/ops | Presenter console | `ops` |

> [!TIP]
> Press **Reset** in the console before a demo. It turns every scenario off and starts with a fresh fleet of 20 cars.

`make down` deletes the cluster.

To let an audience join from their own phones, install Hail on a cluster with a public HTTPS address. See [Cloud install](docs/cloud-install.md).

> [!WARNING]
> Hail is a demo. The laptop install uses fixed, public passwords, so don't expose it to a network you don't trust.

## Troubleshooting

| Problem | Fix |
|---|---|
| `make up` stops with "no kind.local images" or "Images are older than the source" | Run `make images`, then `make up`. |
| `make up` or `make images` says the cluster uses another node image, or `make up` says it does not publish a host port | The cluster is from an older version. Run `make down && make images && make up`. |
| kind can't create the cluster because a port is in use | Free ports 8080, 8081 and 8082 on your computer. |
| `/ops` says "Presenter access only" | You are signed in as a rider. Press **Go to Ride** and log out from the account menu, or open the console in another browser profile. |
| The console says "Preflight: 1 failing" | Click it to see the check. `scenarios-reverted` means a scenario is still on, so revert it or press **Reset**. |
| Phones can't open the join link | They can't reach `localhost`. Use a [cloud install](docs/cloud-install.md). |

## Documentation

- [Demo script](docs/demo-script.md): what to click and say when presenting, and what to skip when time is short.
- [Cloud install](docs/cloud-install.md): the field kit and Helm routes, and the chart values that matter.
- [Architecture](docs/architecture.md): services, namespaces, traffic paths and the event model.
- [Scenarios](docs/scenarios.md): steps, mesh features used and which scenarios can't run together.
- [Development](docs/development.md): repo layout, build and test commands, and settings.

## License

Apache License 2.0. See [LICENSE](LICENSE).

Map data © [OpenStreetMap](https://www.openstreetmap.org/copyright) contributors, available under the Open Database License. Map tiles from [OpenFreeMap](https://openfreemap.org) using the [OpenMapTiles](https://openmaptiles.org) schema.
