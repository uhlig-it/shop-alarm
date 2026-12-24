# shop-alarm — Workshop Alarm System

State machine and supervision for the workshop alarm: arming preconditions, exit/entry delays, trigger fusion (door, person detection, PIR, fire/smoke audio), Frigate profile switching, supervision of the shop bridge and camera, audit events, and the monitoring exporter for the werkstatt dashboard.

MQTT is the single control plane: the service subscribes to the door/PIR/Frigate/bridge topics on the opus broker and publishes the alarm state, fault, attributes, audit events and HA discovery. Since ADR 0009 the arm/disarm/ACK/REARM commands are authenticated: a signer (mqtt-keypad) publishes an Ed25519 proof over a single-use challenge, and Home Assistant uses the trusted local command endpoint on opus. Plaintext `werkstatt/alarm/cmnd` is rejected. The shop Pi and its broker are untrusted; opus is the trust boundary.

Status: implemented, covered by `go test ./...` (state machine, engine wiring via a fake MQTT client, metrics) and deployed on opus as a Docker container (ansible role in the `opus` repo, image `ghcr.io/uhlig-it/shop-alarm`, auto-updated by watchtower). The Home Assistant migration is applied: the MQTT alarm control panel (discovery) is live and the old button automations are replaced. The normative design and the dated verification history are maintained beside this checkout (`DESIGN.md`, `docs/verification-log.md`).

## Run

```sh
MQTT_URL=tcp://localhost:1883 MQTT_USER=shop-alarm MQTT_PASSWORD=... \
STATE_FILE=/var/lib/shop-alarm/state.json HEALTH_ADDR=:9101 \
./shop-alarm
```

## Configuration (environment variables)

| Variable | Default | Meaning |
|---|---|---|
| `MQTT_URL`, `MQTT_USER`, `MQTT_PASSWORD` | `tcp://localhost:1883` | broker connection |
| `TOPIC_PREFIX` | `werkstatt` | root of the alarm topics |
| `STATE_FILE` | `/var/lib/shop-alarm/state.json` | persisted state and deadlines |
| `HEALTH_ADDR` | `:8080` | serves `/healthz` and `/metrics` (set `:9101` for the scrape target) |
| `EXIT_DELAY` | `60s` | arming → door-closed-or-arm deadline |
| `DOOR_CLOSE_CONFIRM` | `5s` | door must stay closed this long during arming before it arms (a reopen cancels it) |
| `DOOR_ESCALATION_DELAY` | `60s` | extra delay with the door still open → triggered |
| `ENTRY_DELAY` | `30s` | pending → triggered |
| `SUPERVISION_CAMERA_DELAY` | `30s` | camera loss while armed → triggered |
| `SUPERVISION_BRIDGE_DELAY` | `5m` | bridge loss while armed → triggered |
| `RECONCILE_DELAY` | `2s` | retained-state settle before reconcile |
| `VERIFY_INITIAL_DELAY`, `VERIFY_RETRY_DELAY` | `2s`, `5s` | Frigate profile verification cadence |
| `LWT_TOPICS` | *(empty)* | device LWT subscription patterns for `werkstatt_device_up` (e.g. `tele/+/LWT`) |
| `FRIGATE_API_URL`, `FRIGATE_API_USER`, `FRIGATE_API_PASSWORD` | *(empty)* | Frigate API (`/api/stats`) |
| `FRIGATE_CAMERA` | `werkstatt` | camera name for the stats fields |
| `STATS_INTERVAL` | `30s` | stats poll cadence |
| `DISCOVERY_PREFIX` | `homeassistant` | HA discovery prefix |
| `SIGNER_KEYS` | *(empty)* | comma-separated `key_id=<base64url Ed25519 public key>`; required when `KEYPAD_ENABLED` is true (ADR 0009) |
| `CHALLENGE_REQUEST_TOPIC` | `<prefix>/alarm/challenge/request` | signer → opus challenge request (QoS 1) |
| `CHALLENGE_TOPIC` | `<prefix>/alarm/challenge` | opus → signer nonce and expiry (QoS 1, not retained) |
| `PROOF_TOPIC` | `<prefix>/alarm/proof` | signer → opus signed envelope (QoS 1) |
| `RESULT_TOPIC` | `<prefix>/alarm/result` | opus → signer command result/rejection (QoS 1, not retained) |
| `CHALLENGE_TTL` | `30s` | lifetime of a single-use challenge |
| `CHALLENGE_RATE_LIMIT`, `CHALLENGE_RATE_WINDOW` | `10`, `60s` | challenge issuance limit per key id |
| `PROOF_FAILURE_LIMIT`, `PROOF_FAILURE_WINDOW` | `10`, `60s` | invalid-proof limit per key id |
| `COMMAND_HTTP_TOKEN` | *(empty)* | bearer token for the local `POST /command` endpoint (Home Assistant path); empty disables it |
| `KEYPAD_ENABLED` | `false` | enable keypad availability/channel wiring (ADR 0003, ADR 0006) |
| `KEYPAD_AVAILABLE_TOPIC` | `<prefix>/keypad/available` | reader retained `online`/`offline` (LWT) |
| `KEYPAD_CHANNEL_TOPIC` | `<prefix>/keypad/channel` | opus → mqtt-router raw `<channel><sign>` (QoS 0, not retained) |
| `KEYPAD_CHANNELS` | `2,3` | allowed channel digits; shop-alarm forwards only these (channel `1` is reserved) |
| `KEYPAD_OFFLINE_GRACE` | `60s` | time offline before the `keypad_offline` fault |

## MQTT contract (topics under `<TOPIC_PREFIX>`)

* `<prefix>/alarm/cmnd` — legacy plaintext `ARM_AWAY`, `DISARM`, `ACK`, `REARM`; **rejected** since ADR 0009 and audited as `rejected_unsigned`
* `<prefix>/alarm/challenge/request` — signer request `{"v":1,"request_id":"…","key_id":"…","action":"…"}`
* `<prefix>/alarm/challenge` — `{"v":1,"request_id":"…","key_id":"…","action":"…","nonce":"<64 hex>","expires":<unix>}`
* `<prefix>/alarm/proof` — `{"v":1,"envelope":"<base64url canonical envelope>","signature":"<base64url Ed25519>","device":"…"}`
* `<prefix>/alarm/result` — `{"v":1,"request_id":"…","key_id":"…","action":"…","result":"…","state":"…"}` (not retained)
* `<prefix>/alarm/state` — retained, HA vocabulary: `disarmed`, `arming`, `armed_away`, `pending`, `triggered`
* `<prefix>/alarm/fault`, `<prefix>/alarm/attributes`, `<prefix>/alarm/available` (LWT), `<prefix>/alarm/events` (audit; the keypad also publishes local PIN-denied/locked events here, without the PIN)
* `<prefix>/keypad/available` — reader availability via MQTT LWT; drives the `keypad` attribute and the `keypad_offline` fault
* `<prefix>/keypad/channel` — raw `<channel><sign>` forwarded to `mqtt-router` while disarmed (QoS 0, not retained)
* `<prefix>/blink1/cmnd` — the triggered strobe: red/black every `FLASH_INTERVAL`, driving the blink(1) on the shop Pi over the bridge. The room light has no actuator and the strip stays off while armed, so the stick is the only strobe (ADR 0007).
* `frigate/profile/set` — `armed`/`disarmed` (reconciliation + switching)
* supervision inputs: `frigate/available`, `frigate/<cam>/detect/state`, `/recordings/state`, `/status/detect`, `frigate/reviews`, `frigate/profile/state`, `$SYS/broker/connection/<remote>/state`

## Monitoring

`/metrics` exposes the `werkstatt-*` gauges consumed by the monitoring dashboard (alarm state, door, bridge, Frigate switches/profile, device LWTs, Frigate stats). Metric contract, dashboard and alerting rules: `monitoring/README.md`; the live vmui dashboard is `monitoring/vmui-werkstatt-dashboard.json` in this repo and is installed by the shop-alarm play in `uhlig-it/infrastructure`.

## Home Assistant

The MQTT alarm control panel is registered via discovery by shop-alarm itself (no YAML needed) as a display-only entity: ADR 0009 removed its working unsigned command path, so discovery leaves `supported_features` empty (no arm modes) and still supplies the required `command_topic` pointing at the legacy plaintext `werkstatt/alarm/cmnd` topic, which shop-alarm rejects and audits as `rejected_unsigned` without changing state. Home Assistant commands the alarm through scripts in `ha/shop_alarm.yaml.j2` (`script.werkstatt_alarm_arm`, `_disarm`, `_ack`, `_rearm`, plus `_silence`/`_unsilence`) that call the trusted local `POST /command` endpoint on opus with the vault bearer token. The package automation `werkstatt_alarm_panel_service_bridge` also maps legacy `alarm_control_panel.alarm_disarm` / `alarm_arm_away` service calls (old Shortcuts and iOS actions) to those scripts; the unsigned MQTT publish from the panel service is still rejected. Notifications are Home Assistant's job: shop-alarm publishes state, fault, attributes (`state`, `since`, `door`, `pirs`, `audio`, `faults`, `profile`, `review_id`, `trigger`) and audit events, and the HA-app automations turn them into pushes — the alarm-triggered push is a *critical* alert (bypasses the iPhone's silent switch / DND). They live in `ha/shop_alarm.yaml.j2` (one HA package); the shop-alarm deploy in `uhlig-it/infrastructure` renders it to `/opt/homeassistant/packages/shop_alarm.yaml`. The fire/smoke push is owned by the mic node's package in `esp32-mic-node`. The panel was renamed to `alarm_control_panel.werkstatt` in the HA UI (2026-09-22). Siri (iPhone and Watch) and the door NFC tags are documented in `docs/siri-and-nfc.md`.

## State machine

The implementation is `internal/alarm/state.go` (`Core`). Every front end enters through the same commands; there is no separate state machine for the panel, Siri, the NFC tags or `mosquitto_pub`.

```mermaid
stateDiagram-v2
    [*] --> disarmed
    disarmed --> disarmed: ARM_AWAY refused (preconditions)
    disarmed --> arming: ARM_AWAY (preconditions ok)
    arming --> armed_away: door stays closed (confirm window)
    arming --> armed_away: exit delay expires, door closed
    arming --> arming: exit delay expires, door open or unknown (escalation)
    arming --> triggered: escalation expires (door_open)
    arming --> disarmed: DISARM
    armed_away --> pending: door opened / PIR / person review
    armed_away --> triggered: fire or smoke
    armed_away --> triggered: camera or bridge loss after grace
    armed_away --> disarmed: DISARM
    pending --> triggered: entry delay expires
    pending --> triggered: fire or smoke
    pending --> triggered: camera or bridge loss after grace
    pending --> disarmed: DISARM
    triggered --> triggered: ACK (silence, stay triggered)
    triggered --> armed_away: REARM
    triggered --> disarmed: DISARM
```

Every `DISARM` edge is the same path and runs the disarm actor sequence. Door and person events while `pending` are audited but do not restart the entry deadline, so they are not drawn. Fire or smoke while `disarmed` is audited as `fire_disarmed` and does not change state. `DISARM` while already `disarmed` is accepted by the machine and re-runs the actor sequence; the HA and NFC front ends skip it. A restart restores the persisted state and deadlines; `[*] --> disarmed` is the fresh-start path.

## Operating the alarm

* The state stays `triggered` until it is **disarmed**; `ACK` only silences the notifications and the strobe and leaves the state `triggered`; `REARM` returns it straight to `armed_away` without the disarm actor sequence (no lights/power/radio), for clearing a false or supervision alarm while the shop stays armed. Disarm from the HA scripts/buttons (`script.werkstatt_alarm_disarm`), the outside NFC tag, Siri on the iPhone/Watch, or the keypad; the inside NFC tag arms. `mosquitto_pub` on `<root>/alarm/cmnd` is rejected since ADR 0009. Setup: `docs/siri-and-nfc.md`.
* Arming assumes "the door closed ⇒ you have left". Closing the door during `arming` starts a 5 s confirmation (`DOOR_CLOSE_CONFIRM`); a reopen within that window cancels it and keeps the alarm `arming` (fix for the 2026-12-23 19:45 sequence). Arm after the door is closed, or arm and leave in one motion; do not stay inside past the exit delay.
* After disarm the alarm is inactive and Frigate returns to the `disarmed` profile (detect/motion/record off).

Full procedure — reviewing footage, clearing the state, and triage by trigger source — is in `docs/runbook.md`.

## Keypad entry (ADR 0003, ADR 0006, ADR 0009)

A USB numeric keypad at the door is an additional local front end for when Home Assistant is unreachable. Since ADR 0009 the reader on the shop Pi holds its own Ed25519 key and an Argon2id PIN verifier (legacy PBKDF2 verifiers are migrated); the alarm stores only the public key (`SIGNER_KEYS`) and never sees the PIN. There are two input modes: a plain PIN + `Enter` is the disarm attempt (verified locally, then signed), and `*0` + `Enter` arms. A wrong PIN while armed is refused locally and published as a `keypad` audit event (`denied`/`locked`, never the PIN); any disarm attempt while disarmed is `ignored` without a comparison, so the keypad is not a PIN oracle while the alarm is off.

The second mode is the no-PIN disarmed-state command set from ADR 0006. `<channel><sign>` + `Enter` (for example `1-`, `1+`) is signed by the keypad and accepted only while disarmed. shop-alarm validates the channel against `KEYPAD_CHANNELS`, audits the attempt, and forwards the raw payload to `mqtt-router` on `<prefix>/keypad/channel`; the router maps the channel to the light, radio or power. The alarm does not know which channel is which. The radio is a toggle: both `2+` and `2-` toggle it, so a second press reaches the desired state.

Each signed attempt runs the challenge round trip: the keypad requests a single-use challenge bound to its key id and action, signs the canonical envelope, and publishes the proof. The alarm verifies the signature, consumes the nonce atomically with the state transition, and applies the existing policy. Every result is published on `<prefix>/alarm/result` (`ok`, `blocked`, `ignored`, `invalid`, `expired`, `replayed`, `unknown_key`, `rate_limited`). A successful keypad disarm carries `source=keypad`; a keypad arm carries `source=keypad` on the `arming` transition. The reader's availability is exposed as the `keypad` attribute and raises `keypad_offline` after `KEYPAD_OFFLINE_GRACE`. The keypad is never an arming precondition. Design record: ADR 0003, ADR 0006 and ADR 0009 in `uhlig-it/infrastructure`; reader and label: [`uhlig-it/mqtt-keypad`](https://github.com/uhlig-it/mqtt-keypad).

To rotate the PIN, update `vault_shop_alarm_pin` in the vault and redeploy `playbooks/services/keypad.yml` (the keypad role derives and writes the verifier; the old one stops matching). To rotate the signing key, remove the keypair file on the keypad host, restart the reader, enroll the new public key printed by `mqtt-keypad -pubkey` in `alarm_core_signer_keys`, and redeploy `playbooks/services/shop-alarm.yml`.

## License

Licensed under the EUPL-1.2 (see `LICENSE`).
