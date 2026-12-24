# Cloud install

A cloud install gives Hail a public HTTPS address, so an audience can join from their own phones. `make up` only installs to a kind cluster, so use one of the two routes below.

## With the field kit

The private repo `mesh-field-kit` installs the mesh, the add-ons and Hail on EKS. It needs access to that repo. Its `docs/reference.md` lists the environment variables and settings to prepare.

1. Install the mesh with the profile `eks-multi-cluster-nodeport-peering-with-hail`. The infra profile to use is under `spec.infra` in the profile's file.
2. Turn on NetworkPolicy enforcement in the cluster's network plugin.
3. Deploy the use case `single-cluster/ride-hailing/hail`.

```bash
mesh base install --profile eks-multi-cluster-nodeport-peering-with-hail --infra <infra profile>
mesh usecase deploy --name single-cluster/ride-hailing/hail --infra <infra profile>
```

By default only the address ranges set in the kit's environment can reach Hail. The use case's description explains how to let audience phones in. Undo that right after the event, because the address is open to everyone until you do.

## With Helm

The chart is at `oci://australia-southeast1-docker.pkg.dev/field-engineering-apac/kasunt/charts/hail`. Chart `0.1.1` installs the images tagged `v0.1.1`.

### What the cluster needs first

| Needed | Details |
|---|---|
| Istio in ambient mode | Set `meshConfig.pathNormalization.normalization` to `MERGE_SLASHES`, so a doubled slash can't get past a path rule. |
| Gateway API CRDs | Install them before kgateway. |
| kgateway 2.5 or newer | Set `waypoint.enabled=true` and `controller.extraEnv.KGW_ENABLE_ISTIO_INTEGRATION=true`. `make up` and the field kit also label its namespace `istio.io/dataplane-mode=ambient`, and Hail is only tested that way. |
| Prometheus | It must run in the mesh, because the policies admit it by its workload identity. It must scrape the waypoints as well as Hail's pods. |
| An OTLP gRPC trace collector | Its namespace must exist. The chart adds a `ReferenceGrant` there and sends it the ingress spans. For the waypoint spans, add the collector to `meshConfig.extensionProviders` and create a `Telemetry` resource in `istio-system` that uses it. Otherwise traces only show the ingress. |
| NetworkPolicy enforcement | Without it the preflight check `stub-isolation` fails, and pods can go around the egress waypoint. |
| A default StorageClass | NATS, Postgres and the map tile cache each claim a 2Gi volume. |
| A TLS certificate | Either cert-manager with a `ClusterIssuer`, or your own TLS Secret in the release namespace. |

`hack/platform.sh` shows how `make up` installs Istio, kgateway, Prometheus and Jaeger on a laptop. `deploy/platform/versions.env` has the versions it uses.

### Values

| Value | Set it to |
|---|---|
| `keycloak.publicURL` | The public address, such as `https://hail.example.com`, with no path. |
| `keycloak.exposeAdmin` | Leave it at `false`, the default, so the Keycloak admin console is not public. |
| `gateway.service.type` | `LoadBalancer` |
| `gateway.service.annotations` | Your cloud's load balancer settings, such as which address ranges may connect. Keep the client's address if you can, because the limit on wrong join codes is per address. |
| `gateway.tls.enabled` | `true`. Plain HTTP then redirects to HTTPS. |
| `gateway.tls.clusterIssuer` | The `ClusterIssuer` to use. Leave it empty to supply the Secret yourself. |
| `gateway.tls.secretName` | The TLS Secret. The default is `ingress-tls`. |
| `mesh.trustDomain` | The mesh's trust domain, if it is not `cluster.local`. If it is wrong, the policies match no one. |
| `prometheus.url`, `prometheus.namespace`, `prometheus.serviceAccount`, `prometheus.podLabels` | Where Prometheus is and what it runs as. The console reads its numbers from it. |
| `prometheus.podMonitor.enabled` | `true` if Prometheus ignores the `prometheus.io` annotations. This needs the Prometheus Operator. |
| `tracing.backend.name`, `tracing.backend.namespace`, `tracing.backend.port` | The Service of the trace collector. |
| `history.seedTimeZone` | The time zone for the sample ride history, such as `Europe/London`. |

Leave `keycloak.testPasswords` empty, so that the chart generates the passwords. Never use `deploy/platform/local-values.yaml` here: its passwords are public, and it exposes the Keycloak admin console.

### Install

Only `helm install` and `helm upgrade` work. The chart reads its generated passwords and keys back from the cluster, so `helm template | kubectl apply`, or a GitOps tool that renders charts without access to the cluster, replaces them on every sync. Keycloak and Postgres keep the first ones, so sign-in and the ride history then fail.

Put your values in `cloud-values.yaml`. The chart contains its own namespace, so create it first and let Helm take it over:

```bash
kubectl create namespace rideshare
kubectl label namespace rideshare app.kubernetes.io/managed-by=Helm
kubectl annotate namespace rideshare meta.helm.sh/release-name=hail meta.helm.sh/release-namespace=rideshare

helm upgrade --install hail oci://australia-southeast1-docker.pkg.dev/field-engineering-apac/kasunt/charts/hail \
  --version 0.1.1 --namespace rideshare --values cloud-values.yaml --wait --timeout 10m
```

Then get the load balancer's address and point the DNS name in `keycloak.publicURL` at it:

```bash
kubectl -n rideshare get gateway ingress
```

This order needs an issuer that uses DNS-01. Helm 4 waits for the certificate, and an HTTP-01 issuer can't issue it until the DNS name points at the load balancer, so the first install would time out.

If the install times out with "Certificate/rideshare/ingress not ready", see why with `kubectl -n rideshare describe certificate ingress`. After an error from the certificate authority, cert-manager waits an hour before it tries again. To retry now, run [`cmctl`](https://cert-manager.io/docs/reference/cmctl/) `renew ingress -n rideshare`, then install again.

### Uninstall

This deletes all of Hail's namespaces, with their volumes and data:

```bash
helm uninstall hail --namespace rideshare --wait --timeout 10m
kubectl -n rideshare wait service -l gateway.networking.k8s.io/gateway-name=ingress --for=delete --timeout=10m
```

Helm ends with "Failed to purge the release: release: not found". That is expected: the chart contains the namespace where Helm keeps its record of the release. Keep your cloud's load balancer controller installed until the second command finishes, because nothing else can delete the load balancer.

## After either install

This reads the password of `ops`, `demo-rider-1` and `demo-rider-2`:

```bash
kubectl -n rideshare-infra get secret keycloak-credentials -o jsonpath='{.data.FIXTURE_PASSWORD}' | base64 -d
```

Open `/ops` on the public address, sign in as `ops` and check that the badge says **Preflight ok**. [Demo script](demo-script.md) covers what to do next.
