# Runbook — operating the workshop alarm

What to do once the alarm has triggered, and where to look when something seems off. The normative design is `DESIGN.md` (beside this checkout) and the dated history is `docs/verification-log.md`; this file is the operator's view.

## Quick reference (Werkstatt dashboard)

| Situation | Action |
|---|---|
| Alarm is `triggered` — review first | Open [Frigate Werkstatt](https://eye.tailnet-204f.ts.net/#werkstatt), then run **Alarm bestätigen (ACK)** (`script.werkstatt_alarm_ack`): stops push repeats and the strobe, state stays `triggered`. |
| False or supervision alarm, shop should stay armed | Run **Alarm re-arm (REARM)** (`script.werkstatt_alarm_rearm`): state → `armed_away`, Frigate stays `armed`, no lights/power/radio sequence. |
| End the alarm / leaving the shop | Run **Alarm entschärfen** (`script.werkstatt_alarm_disarm`): state → `disarmed`, Frigate switches to `disarmed` (detect, motion and recording off). |
| Arm the shop again | Close the door and keep the PIRs quiet, then run **Alarm scharf schalten** (`script.werkstatt_alarm_arm`): 60 s exit delay, then `armed_away` and Frigate switches to `armed`. |
| Message flood or flapping alarm | Run **Alarm stumm** (`script.werkstatt_alarm_silence`): persistently silences every push and sends `ACK`; undo with `script.werkstatt_alarm_unsilence`. |
| Home Assistant unreachable | Use the keypad at the door: PIN + Enter disarms (verified locally and signed). |

## Review the event

* Frigate UI — Videos → Review (and the Events/History view): `https://eye.tailnet-204f.ts.net`. Reachable from the phone over the tailnet; this is the link the HA push carries.
* The shop-side live stream (mediamtx) is `http://shop:8888/cam/` — LAN/tailnet only; handy when the tailnet path to Frigate is slow.
* API forensics: `curl 'http://opus:5000/api/events?limit=20'` or `curl 'http://opus:5000/api/events?label=person&limit=20'` (label, camera, `start_time`/`end_time`, `data.max_severity`). The `/api/reviews` endpoint 404s on the deployed 0.18 (`Camera not found`) — use `/api/events` and the UI.
* The audit stream `werkstatt/alarm/events` (not retained) carries every command, transition, trigger, fault and ACK as JSON. Subscribe to it **before** reproducing a problem: `mosquitto_sub -t 'werkstatt/alarm/events' -v`.

## Clear the alarm state

The state stays `triggered` until someone **disarms** or **re-arms** it, and the 2-minute HA pushes keep coming until then. Three different actions:

* **Silence (`ACK`)** — stops the notifications and the strobe (blink1; the room light has no actuator); the state stays `triggered` and the panel stays red. Use it while you review the footage. It also turns HA's `input_boolean.werkstatt_alarm_muted` on, which is what suppresses the HA repeats.
* **Re-arm (`REARM`)** — the quiet way out of `triggered`: state → `armed_away` in one step, Frigate stays `armed`, and **no** actor sequence runs (no lights, power strip or radio). Use it for a false or supervision alarm (camera/bridge loss) when the shop should stay armed. Re-arm from the HA script `script.werkstatt_alarm_rearm` (or the local command endpoint).
* **Disarm** — resolves the episode: state → `disarmed`, everything stops, and Frigate switches to the `disarmed` profile (detect, motion and recording off — the privacy floor). The alarm is inactive until you arm it again.

### Silence everything while a loop is flapping

When the alarm keeps re-triggering (for example `camera_loss` while Frigate cannot reach the shop), `ACK` alone is not enough: a `REARM` or `DISARM` clears `input_boolean.werkstatt_alarm_muted`, and the next trigger pushes again. Use the persistent silence instead:

* **In the Home Assistant app:** run the script `script.werkstatt_alarm_silence` ("Werkstatt Alarm: silence everything"). It sets `input_boolean.werkstatt_alarm_silenced`, which gates every workshop-alarm push automation, and sends `ACK` to stop the strobe. `script.werkstatt_alarm_unsilence` clears the flag when the incident is over.
* From HA Developer Tools → Actions: `script.turn_on`, target `script.werkstatt_alarm_silence`.
* Put `script.werkstatt_alarm_silence` on a dashboard or in an iOS widget/shortcut for one-tap access. The `input_boolean.werkstatt_alarm_silenced` switch works too if you only need to toggle the kill switch.
* This silences notifications without changing the alarm state; disarm or re-arm separately once the cause is fixed.

### Silence without disarming (`ACK`)

* **In the Home Assistant app: the script `script.werkstatt_alarm_ack` ("Werkstatt Alarm: silence (ACK)").** Add it to a dashboard, or into an iOS widget/shortcut, for one-tap access.
* From a shell on opus, call the local endpoint with the vault token: `curl -fsS -X POST http://localhost:9101/command -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"action":"ACK"}'`. Plaintext `mosquitto_pub` on `werkstatt/alarm/cmnd` is rejected since ADR 0009.
* Toggling `input_boolean.werkstatt_alarm_muted` by hand only silences the HA pushes — it does **not** stop the strobe. Use `ACK` for both.
* `ACK` while the alarm is not triggered does nothing (the mute is guarded on the `triggered` state), so it cannot silence a future alarm.

### Clear while staying armed (`REARM`)

`REARM` is `DISARM` without the leaving-the-shop actor sequence: `triggered` → `armed_away` directly, so the lights, power strip and radio are untouched and Frigate stays in the `armed` profile. This is the verb for a **false or supervision alarm** — e.g. the 2026-10-10 `camera_loss` at 06:36, where the camera stream crash-looped while nobody was in the shop.

* **In the Home Assistant app: the script `script.werkstatt_alarm_rearm` ("Werkstatt Alarm: re-arm (REARM)").**
* From a shell on opus: the same local endpoint with `{"action":"REARM"}` (or a signed proof from the keypad).
* REARM is a no-op unless the state is exactly `triggered`, and it does **not** run the arming preconditions (door closed, PIRs quiet): it assumes the shop was armed before the alarm, so it just puts the state back. If the underlying supervision condition is still live (e.g. the camera is still down) the alarm re-trips after its grace period — re-arm once it has recovered.
* The HA-mute helper is cleared on REARM too (same as on DISARM), so the next alarm notifies again.

### Disarm

If you just want everything to stop, **Disarm does that too** — it silences the notifications and the strobe *and* resolves the episode. The `ACK` script above is only for "quiet, but leave it triggered while I review".

1. Home Assistant app → run `script.werkstatt_alarm_disarm` (the alarm panel entity is display-only since ADR 0009; its arm modes are disabled and its MQTT command topic is the rejected legacy topic).
2. The outside NFC tag (the phone must be signed in to the HA app; the inside tag arms, it does not disarm). Setup and caveats: `docs/siri-and-nfc.md`.
3. Siri on the iPhone/Watch: "Hey Siri, Disarm Workshop", or run the same shortcut from the Shortcuts app.
4. Home Assistant → Developer Tools → Actions → `script.turn_on`, target `entity_id: script.werkstatt_alarm_disarm`.
5. At the door: enter the PIN + Enter on the keypad (verified locally, signed for the alarm).
6. From a shell on opus: `curl -fsS -X POST http://localhost:9101/command -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"action":"DISARM"}'`. Plaintext `mosquitto_pub` on `werkstatt/alarm/cmnd` is rejected and audited as `rejected_unsigned`.

After disarming: review, fix whatever caused it, and re-arm when you leave (arm from `script.werkstatt_alarm_arm`, Siri, or the inside NFC tag). Arming runs the 60 s exit delay and switches Frigate to the `armed` profile.

## The door/exit gotcha (cause of the 2026-09-24 false alarm)

Arming assumes "the door closed ⇒ you have left". Closing the door during `arming` now starts a 5 s `DOOR_CLOSE_CONFIRM` window; the alarm arms only if the door stays closed for the whole window. Reopening the door within those 5 s cancels the confirmation and keeps the alarm `arming`.

This is the fix for the 2026-12-23 19:45 sequence: the alarm was armed at 19:45:32, the door opened at 19:45:36.787, closed at 19:45:42.208 and reopened 0.763 s later at 19:45:42.971. Previously the close armed immediately and the reopen started the 30 s entry delay; now the reopen cancels the confirmation. When the door finally closes and stays closed for 5 s → `armed_away` (`source: door_closed`). The alarm still triggers if the door is open at the exit deadline and remains open through the escalation grace (120 s total). Arm **after** the door is closed, or arm and leave in one motion (arm → open → close, without re-opening); do not stay inside past the exit delay. The transition diagram is in the [README](../README.md#state-machine).

The inside NFC tag follows the same rule: open the door, scan the tag, step out and close the door (the door must stay closed for the 5 s confirmation window), or scan with the door closed and open/close it immediately. Do not arm and then stay inside past the exit delay. Details: `docs/siri-and-nfc.md`.

## Which trigger was it?

The audit event (`werkstatt/alarm/events`) carries the source, and the HA push labels it from the `trigger` attribute:

* `entry_delay` — a `pending` ran out; the `pending` came from the door opening (or a person review, once person detection is armed) while `armed_away`.
* `door_open` — arming with the door still open past the exit delay **and** the extra escalation grace (120 s total).
* `camera_loss` — `frigate/<cam>/status/detect` offline, or `frigate/available` offline **and** the Frigate API unreachable, for ≥ 30 s while armed.
* `bridge_loss` — the shop↔opus MQTT bridge down for ≥ 5 min while armed.
* `fire`, `person`, `pir` — audio fire/smoke, a person review, or a PIR.

Live state: the retained `werkstatt/alarm/attributes` has `state`, `since`, `door`, `pirs`, `audio`, active `faults` and `review_id`; the retained `werkstatt/alarm/fault` is the oldest active fault (empty when none).

## The whole shop is offline (`bridge_loss`)

When the shop Pi — or the whole site — goes down, the alarm trips on `bridge_loss`: the shop↔opus MQTT bridge down for ≥ 5 min while armed. This is the documented fallback. The camera usually fails first, but a crash-looping stream process can keep `frigate/<cam>/status/detect` flapping `online`, so the `camera_loss` trigger never holds for its 30 s and the bridge timer is what actually catches the outage.

* Confirm it is the site, not just the Pi: on opus, `tailscale status | grep -E 'shop|pascal'`. **`shop` and `pascal` both offline = shared site infrastructure (mains or the site network); `shop` alone = the shop box.** Same rule as the reliability dashboard.
* Once the bridge is down, the shop-side signals are untrustworthy: a retained `werkstatt/door closed` or a socket `LWT Online` is stale, not evidence.
* Nothing is remotely power-cyclable (the plugs route through the Pi), so recovery is a site visit — `github.com/uhlig-it/infrastructure/blob/main/docs/on-site-recovery.md`.
* The alarm is doing its job. Silence it with `ACK` while you arrange the visit, and `DISARM` only once the site is healthy (there will be no footage from the outage).

## One-place health

* vmui dashboard "Workshop alarm": `https://metrics.tailnet-204f.ts.net/vmui` (alarm state, door, bridge, camera, detect/recordings, devices).
* vmui dashboard "Shop machine reliability": `shop_health`, `up{shop:9100}` / `up{pascal:9100}`, and the mains plugs — the shop-vs-pascal rule for telling a Pi fault from a site outage.
* shop-alarm directly: `curl http://opus:9101/metrics`.
* Log: `ssh opus 'docker logs --since 1h shop-alarm'`.

## Known gotchas

* `frigate/available` and `werkstatt/alarm/available` are retained LWTs that go stale after a broker restart; an opus cron guard (`roles/mosquitto` in the opus repo) republishes `online` every 2 min while the owner answers its health probe. A stale `offline` is therefore not evidence of a dead service.
* That same 2-minute guard republish makes shop-alarm reconcile — one `frigate/profile/set` plus a retained state republish every 2 min. Benign, but it is visible in the log.
* While `disarmed` there is no detection, motion or recording, so the camera sees nothing and no person/camera trigger can fire.
* `/api/reviews` returns 404 on Frigate 0.18 (`Camera not found`); the review data lives in the Frigate UI and in `/api/events`.
* **The camera needs a *direct* Tailscale path between opus and the shop.** If `tailscale status` shows shop↔opus as `relay` (not `direct`), the DERP relay cannot carry the H.264 stream: mediamtx logs `reader is too slow, discarding frames`, Frigate's ffmpeg crash-loops, `werkstatt_camera_fps` drops to ~0, snapshots fail (`Snapshot not available`) and the alarm trips on `camera_loss`. This can happen with no change on the hosts — the routers' NAT mappings for the tailscaled port go bad (2026-09-25: the shop rebooted and the direct path never came back). **Fix:** set `PORT="41642"` in `/etc/default/tailscaled` on **both** opus and the shop, then restart `tailscaled`; the direct path returns immediately. Check with `tailscale status | grep shop`.
