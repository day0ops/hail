# Demo script

This is a running order for presenting Hail live from the console at `/ops`. It lists what to click, what to say and what the audience sees. [Scenarios](scenarios.md) explains how each scenario works.

## Before you start

1. Open the console in one browser profile and sign in as `ops`.
2. Open the rider app in a second browser profile, or on another device, and sign in as `demo-rider-1`. Two tabs in one profile share a sign-in, so the console would open as the rider and show "Presenter access only".
3. In the console, press **Reset**, then **Reset** again in the dialog. Wait for "Demo reset in ..." at the top of the map.
4. Check that the badge in the top bar says **Preflight ok**. This can take up to a minute after a reset. If it says "Preflight: 1 failing", click it to see which check failed and why.
5. Check that cars move on the map and that **Active trips** is above 0.
6. If the audience will join, open **Join the ride** and scan the code with your own phone. This needs an install with a public HTTPS address, see [Cloud install](cloud-install.md). A laptop install shows "Phones can't reach localhost".

> [!CAUTION]
> Never upload or share `web/e2e/test-results`. The traces that the browser tests leave there can contain a password.

## Running order

The times are rough and include talking.

| Order | Part | Minutes | If you are short on time |
|---|---|---|---|
| 1 | Opening | 3 | Keep |
| 2 | Zero-trust lock-down | 5 | Keep |
| 3 | Pricing canary | 5 | Keep |
| 4 | Identity routing | 3 | Skip third |
| 5 | Dispatch mirror | 3 | Skip first |
| 6 | Fault injection | 5 | Skip fourth |
| 7 | Resilience | 5 | Keep |
| 8 | Egress control | 3 | Skip second |
| 9 | Replay read model | 2 | Skip last |
| 10 | Close | 1 | Keep |

All of it takes about 35 minutes. The parts marked Keep take about 20. The scenarios are in the same order as the cards in the console.

## How the cards work

- **Start** runs a scenario's first step and opens its card. The button then changes to **Next:** and the name of the next step.
- After each step, a message at the top of the map says what was done and how long it took.
- Once a step has applied YAML, the card shows the start of it. **Expand** opens all of it, with a **Copy** button.
- **Revert** undoes the scenario. Revert each scenario before you start the next one. Some can't run together, and the preflight badge reports a failure while any scenario is active.
- Most numbers cover the last minute, so allow a full minute after a step before you read them out.

## 1. Opening

**Click:** Nothing at first. If guests can join, press **Join the ride** and leave the QR code up while people scan it.

**Say:** "This is a ride-hailing company running live. The riders and drivers are simulated, but each trip goes through real services on Kubernetes. The services do not encrypt their traffic or check who is calling them. That job is left to the mesh."

**The audience sees:** Coloured cars on a trip, grey cars that are idle, and trip events under **Live events**. On their phones, guests press **Start riding** and book a ride. A guest's car is pink on the map, with a label such as "Guest 3FA2".

## 2. Zero-trust lock-down

Start this at least a minute after a reset. The attacks need a trip in progress and a few events to steal.

1. **Click Start.** This runs "Attack (open)".
   **Say:** "One pod in this cluster has been taken over. It asks for a rider's history, ends someone else's trip and reads events straight from the message broker."
   **The audience sees:** Three attacks under **Last attack**. The first two show `200` and the third shows how many events it read. **Live events** shows `PROBE OK` lines.
2. **Click Next: Lock down.**
   **Say:** "Now we apply mutual TLS and rules about which workload may call which. No service is changed or restarted."
   **The audience sees:** "Lock down applied" and "verified in" a number of seconds. Verified means the attacks were tried and refused. The YAML appears on the card.
3. **Click Next: Attack again.**
   **Say:** "It is the same pod with the same attacks. The waypoint refuses the HTTP calls, and ztunnel cuts the connection to the broker."
   **The audience sees:** `403 RBAC`, `403 RBAC` and `L4 reset`, next to the first results crossed out. **Live events** shows `PROBE BLOCKED` lines. The **4xx / min** tile says "403s expected during lock-down". Cars keep moving.
4. **Click Revert.**

If the second attack shows `Error`, there may have been no trip in progress to attack. After the last step, **Rerun probes** tries again.

## 3. Pricing canary

1. **Click Start.** This applies the 0% step.
   **Say:** "A new pricing version is running, but it gets no traffic yet."
   **The audience sees:** The bar under **Quotes in the last minute**, with all quotes on v1.
2. **Click Next: 20%** and wait a minute.
   **Say:** "One route now sends a fifth of the quotes to v2. Nothing was deployed again."
   **The audience sees:** The v2 share climbs to about 20%. It moves a little, because it counts real quotes.
3. **Click Expand** to show the weights in the `HTTPRoute`, then close the panel.
4. **Click Next: 50%**, then **Next: 100%**.
   **The audience sees:** The bar moves to v2.
5. **In the rider app,** choose a drop-off and press **See price**.
   **The audience sees:** The tag "Pricing v2" next to the fare. For the same trip, v2 costs more than v1.
6. **Click Revert.**

## 4. Identity routing

1. **Click Start.** This runs "Beta riders to v2".
   **Say:** "This time the split is by who the rider is. The gateway takes the rider's tier from the sign-in token, and the mesh routes on it."
   **The audience sees:** Under **Quotes by tier in the last minute**, after a minute, Beta shows `100% v2` and Standard shows `100% v1`.
2. **In the rider app,** get a price as `demo-rider-1`, who is a beta rider.
   **The audience sees:** "Pricing v2". `demo-rider-2` is a standard rider and gets "Pricing v1". Log out from the account menu to switch riders.
3. **Click Revert.**

## 5. Dispatch mirror

1. **Click Start.** This runs "Shadow v2 matcher". Wait 10 seconds, then book a ride in the rider app. All the numbers show within about 10 seconds. Without a ride of your own they can take a few minutes.
   **Say:** "Every request to match a driver is now copied to a new matcher. Its answers are thrown away, so we can compare the two without risk to a ride."
   **The audience sees:** Under **v1 serves, v2 shadows**, the pickup time for v1 and v2 and the number of mirrored requests. Rides carry on as before.
2. **Click Revert.**

## 6. Fault injection

Book a ride yourself and the effect shows about 10 seconds later. On simulated trips alone it usually takes about a minute, and sometimes longer than 90 seconds.

1. **Click Start.** This runs "Inject 100% 503". Wait 10 seconds, because a ride booked sooner can still get a driver. Then book a ride in the rider app: choose a drop-off, press **See price**, then **Confirm ride**.
   **Say:** "Every call to the matching service now fails. The mesh returns the error, and the service itself is healthy."
   **The audience sees:** The rider app changes from "Finding your driver" to "Still searching" after 10 seconds. On the card, **Still searching** goes above 0 and turns red.
2. **Click Next: Inject 12 s delay.**
   **Say:** "Slow is often worse than broken. Now each match works, but takes 12 seconds."
   **The audience sees:** Riders get a driver, but late. **Time to match p50** goes above 10 seconds and turns red. This can take up to 3 minutes on simulated trips.
3. **Click Revert.**
   **The audience sees:** The red numbers recover and turn green over the next minute or so. Riders still waiting get a driver.

Don't leave the 503 step on for long. After 2 minutes without a driver, a ride ends with "No drivers available".

Wait until the numbers are back to normal before you start Resilience, because it uses the same ones.

## 7. Resilience

1. **Click Start.** This runs "Break one replica". Book a ride in the rider app. If the numbers don't move, cancel it and book again. Simulated riders book only 2 to 3 rides a minute, so your own rides help.
   **Say:** "One of three matching replicas is sick. It fails some requests and hangs on others, so about a third of matches go wrong."
   **The audience sees:** **Success rate** drops below 90% and turns red.
2. **Click Next: Apply retries.**
   **Say:** "The mesh now tries a failed call again and takes the bad replica out of use. The replica is still broken and the code has not changed."
   **The audience sees:** **Success rate** recovers and turns green, and **Pods ejected** goes to 1. This can take up to 3 minutes, and booking rides speeds it up.
3. **Click Revert.**

## 8. Egress control

1. **Click Start.** This runs "Exfiltrate (open)".
   **Say:** "The attacker now sends a rider's record to a server outside the cluster." The record is made up.
   **The audience sees:** Under **Traffic leaving the mesh**, the upload to `exfil.example` shows `200`.
2. **Click Next: Lock egress.**
   **Say:** "One policy says that only the payment service may leave, and only to the payment provider."
3. **Click Next: Exfiltrate again.**
   **The audience sees:** The upload shows `403 RBAC`, next to the first result crossed out. The payments line below it still counts captures.
4. **Click Revert.**

## 9. Replay read model

This works best late in the demo, when there are more events to replay. A reset clears them.

1. **Click Start.** This runs "Kill query service".
   **Say:** "The service behind this map is gone, with everything it held in memory. The events are the source of truth, so the new pods rebuild it from them."
   **The audience sees:** "Rebuilding read model" covers the map for a moment, then the cars return. The card shows **Events replayed** and how long it **Took**.
2. **Click Revert.** This only marks the scenario as finished.

## 10. Close

**Say:** "We encrypted, authorised, shifted, copied, broke and repaired live traffic. All of it was policy, and every piece of YAML is on the cards."

If guests joined, press **End session** and confirm. It changes the join code, removes every guest and their rides, and resets the demo. If no one joined, **Reset** is enough.

## If something goes wrong

| What you see | What to do |
|---|---|
| "Busy, try again" | Another step or a reset is still running. Wait for it, then click again. |
| "State is unclear after a manual change" | Press **Revert scenario** on the card. |
| A step fails | Press **Revert** if the card shows it, then start the scenario again. If that does not help, press **Reset**. |
| "Blocked by ..." on a card | Revert the scenario it names. |
| A reset fails | The dialog shows which step failed. Press **Retry**, which is safe. |
