# shop-alarm — Workshop Alarm System

State machine and supervision for the workshop alarm: arming preconditions, exit/entry delays, trigger fusion (door, person detection, PIR, fire/smoke audio), Frigate profile switching, supervision of the shop bridge and camera, audit events, and the monitoring exporter for the werkstatt dashboard.

Everything is MQTT-only: the service subscribes to the door/PIR/Frigate/bridge topics on the opus broker and publishes the alarm state, fault, attributes, audit events and HA discovery. The shop Pi and its broker are untrusted; opus is the trust boundary.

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

## MQTT contract (topics under `<TOPIC_PREFIX>`)

* `<prefix>/alarm/cmnd` — `ARM_AWAY`, `DISARM`, `ACK`, `REARM` (never retained)
* `<prefix>/alarm/state` — retained, HA vocabulary: `disarmed`, `arming`, `armed_away`, `pending`, `triggered`
* `<prefix>/alarm/fault`, `<prefix>/alarm/attributes`, `<prefix>/alarm/available` (LWT), `<prefix>/alarm/events` (audit)
* `frigate/profile/set` — `armed`/`disarmed` (reconciliation + switching)
* supervision inputs: `frigate/available`, `frigate/<cam>/detect/state`, `/recordings/state`, `/status/detect`, `frigate/reviews`, `frigate/profile/state`, `$SYS/broker/connection/<remote>/state`

## Monitoring

`/metrics` exposes the `werkstatt-*` gauges consumed by the monitoring dashboard (alarm state, door, bridge, Frigate switches/profile, device LWTs, Frigate stats). Metric contract, dashboard and alerting rules: `monitoring/README.md`; the live vmui dashboard is `monitoring/vmui-werkstatt-dashboard.json` in this repo and is installed by the shop-alarm play in `uhlig-it/infrastructure`; the Grafana-format copy is `monitoring/werkstatt-dashboard.json`.

## Home Assistant

The MQTT alarm control panel is registered via discovery by shop-alarm itself (no YAML needed), together with two chained buttons: **Werkstatt silence (ACK)** and **Werkstatt re-arm (REARM)**, both available only while the alarm is `triggered` (HA's alarm card has only Arm away / Disarm). Notifications are Home Assistant's job: shop-alarm publishes state, fault, attributes (`state`, `since`, `door`, `pirs`, `audio`, `faults`, `profile`, `review_id`, `trigger`) and audit events, and the HA-app automations turn them into pushes — the alarm-triggered push is a *critical* alert (bypasses the iPhone's silent switch / DND). They live in `ha/shop_alarm.yaml.j2` (one HA package: the two helpers plus all six automations); the shop-alarm deploy in `uhlig-it/infrastructure` renders it to `/opt/homeassistant/packages/shop_alarm.yaml`. The fire/smoke push is owned by the mic node's package in `esp32-mic-node`. The panel was renamed to `alarm_control_panel.werkstatt` in the HA UI (2026-09-22). Siri (iPhone and Watch) and the door NFC tags are documented in `docs/siri-and-nfc.md`.

## State machine

The implementation is `internal/alarm/state.go` (`Core`). Every front end enters through the same commands; there is no separate state machine for the panel, Siri, the NFC tags or `mosquitto_pub`.

```mermaid
stateDiagram-v2
    [*] --> disarmed
    disarmed --> disarmed: ARM_AWAY refused (preconditions)
    disarmed --> arming: ARM_AWAY (preconditions ok)
    arming --> armed_away: door closes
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

* The state stays `triggered` until it is **disarmed**; `ACK` only silences the notifications and the strobe and leaves the state `triggered`; `REARM` returns it straight to `armed_away` without the disarm actor sequence (no lights/power/radio), for clearing a false or supervision alarm while the shop stays armed. Disarm from the HA panel (`alarm_control_panel.werkstatt`), the outside NFC tag, Siri on the iPhone/Watch, or `mosquitto_pub -t <root>/alarm/cmnd -m DISARM`; the inside NFC tag arms. Setup: `docs/siri-and-nfc.md`.
* Arming assumes "the door closed ⇒ you have left". Arming with the door already open, then closing it and re-opening it to step out, arms first and trips the 30 s entry delay on the way out. Arm after the door is closed, or arm and leave in one motion.
* After disarm the alarm is inactive and Frigate returns to the `disarmed` profile (detect/motion/record off).

Full procedure — reviewing footage, clearing the state, and triage by trigger source — is in `docs/runbook.md`.

## License

Licensed under the EUPL-1.2 (see `LICENSE`).
