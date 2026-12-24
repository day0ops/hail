# Scenarios

A presenter starts scenarios from the console at `/ops`. A step either applies YAML, which its card then shows, or runs an action such as an attack. **Revert** undoes the scenario. **Reset** reverts every scenario at once.

| Scenario | Steps | How it works |
|---|---|---|
| Zero-trust lock-down | Attack, lock down, attack again | Strict mutual TLS and `AuthorizationPolicy` rules by workload identity, at ztunnel and at the waypoint. |
| Pricing canary | 0%, 20%, 50%, 100% | An `HTTPRoute` on `pricing` with weighted backends. |
| Identity routing | Beta riders to v2 | An `HTTPRoute` that matches the rider's tier header. |
| Dispatch mirror | Shadow the v2 matcher | An `HTTPRoute` on `matching` with a request mirror. |
| Fault injection | 503 errors, then a 12 second delay | A `VirtualService` fault rule at the waypoint. |
| Resilience | Break one replica, then apply retries | A `VirtualService` retry policy and a `DestinationRule` that ejects the bad replica. |
| Egress control | Leak data, lock egress, try again | An `AuthorizationPolicy` on the egress waypoint that only lets `payment` out. |
| Replay read model | Kill the query service | The new pods rebuild the live view from JetStream. |

## Scenarios that can't run together

- Pricing canary and identity routing both route `pricing`.
- Dispatch mirror, fault injection and resilience all change `matching`.

The console greys out a blocked scenario and names the one blocking it.

## Presenting

The [demo script](demo-script.md) has a full running order. In short:

- Press **Reset** before you start. The preflight badge should then show no failures. It reports a failure while a scenario is active, which is expected.
- Fault injection shows about 10 seconds after you book a ride yourself. Wait 10 seconds after the step before you book. On simulated trips alone it usually takes about a minute, and sometimes longer than 90 seconds.
- Use separate browser profiles, or separate devices, for the presenter and a rider.
- **Join the ride** shows the QR code. Guests need an address their phones can reach, so the laptop install on `localhost` only works for guests on the same machine.
- **End session** resets the demo, deletes all guests and their rides, and changes the join code.
