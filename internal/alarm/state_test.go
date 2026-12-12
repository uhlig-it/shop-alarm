package alarm

import (
	"testing"
	"time"

	"github.com/uhlig-it/shop-alarm/internal/config"
)

// recorder implements Sink for tests.
type recordedPublish struct {
	topic    string
	payload  string
	qos      byte
	retained bool
}

type recorder struct {
	states    []Data
	faults    [][]byte
	events    []string
	eventData []map[string]string
	flashes   []bool
	attrs     []Attributes
	armSeq    int
	disarmSeq int
	verify    int
	keypadRes []string // "result|state|action" per attempt
	publishes []recordedPublish
}

func (r *recorder) Publish(topic string, payload []byte, qos byte, retained bool) {
	r.publishes = append(r.publishes, recordedPublish{topic, string(payload), qos, retained})
}
func (r *recorder) StateChanged(d Data)   { r.states = append(r.states, d) }
func (r *recorder) FaultChanged(p []byte) { r.faults = append(r.faults, p) }
func (r *recorder) Event(kind string, details map[string]string) {
	r.events = append(r.events, kind)
	r.eventData = append(r.eventData, details)
}
func (r *recorder) Attributes(a Attributes) { r.attrs = append(r.attrs, a) }
func (r *recorder) Flash(on bool)           { r.flashes = append(r.flashes, on) }
func (r *recorder) ArmSequence()            { r.armSeq++ }
func (r *recorder) DisarmSequence()         { r.disarmSeq++ }
func (r *recorder) VerifyProfile()          { r.verify++ }
func (r *recorder) KeypadResult(result, state, action string) {
	r.keypadRes = append(r.keypadRes, result+"|"+state+"|"+action)
}

func testClock(start time.Time) (func() time.Time, *time.Time) {
	t := start
	return func() time.Time { return t }, &t
}

func testCore(t *testing.T, into *recorder) (*Core, *time.Time) {
	t.Helper()
	cfg := config.Config{
		ExitDelay:              60 * time.Second,
		DoorEscalation:         60 * time.Second,
		EntryDelay:             30 * time.Second,
		PreArmSweep:            60 * time.Second,
		SupervisionBridgeDelay: 5 * time.Minute,
		FrigateCameraName:      "werkstatt",
	}
	now, clock := testClock(time.Date(2026, 9, 20, 20, 0, 0, 0, time.UTC))
	c := NewCore(cfg, into, now)
	return c, clock
}

func armedBaseline(c *Core) {
	c.FrigateAvailable("online")
	c.DetectState(true)
	c.RecordingsState(true)
	c.BridgeState(true)
	c.Door(false) // door closed
}

func TestArmHappyPathDoorClosed(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)

	c.Command(CmdArmAway)
	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want arming", got)
	}
	if r.armSeq != 1 {
		t.Fatalf("ArmSequence called %d times, want 1", r.armSeq)
	}
	if !HasDeadline(c.Snapshot().ExitDeadline) {
		t.Fatal("exit deadline not set")
	}

	// Door closes during the exit delay -> armed immediately.
	*clock = clock.Add(10 * time.Second)
	c.Door(false)
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if HasDeadline(c.Snapshot().ExitDeadline) {
		t.Fatal("exit deadline still set after arming")
	}
}

func TestArmExitDelayDoorOpenEscalates(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)

	c.Command(CmdArmAway)
	c.Door(true) // door stays open during the exit delay
	*clock = clock.Add(60 * time.Second)
	c.ExitExpired()

	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want still arming", got)
	}
	if !HasDeadline(c.Snapshot().EscalationDeadline) {
		t.Fatal("escalation deadline not set")
	}
	if !hasEvent(r, "arming_door_open") {
		t.Fatalf("events = %v, want arming_door_open", r.events)
	}

	*clock = clock.Add(60 * time.Second)
	c.EscalationExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
	if len(r.flashes) == 0 || !r.flashes[len(r.flashes)-1] {
		t.Fatal("flash not started")
	}
}

func TestArmPreconditionsRefuse(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)

	// Frigate unknown, door unknown -> refuse.
	c.Command(CmdArmAway)
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("fault not published")
	}
	if !hasEvent(r, "arm_failed") {
		t.Fatalf("events = %v, want arm_failed", r.events)
	}
}

func TestArmPreconditionsPIR(t *testing.T) {
	cfg := config.Config{
		ExitDelay:      60 * time.Second,
		DoorEscalation: 60 * time.Second,
		EntryDelay:     30 * time.Second,
		PreArmSweep:    60 * time.Second,
		PIRTopics:      []string{"werkstatt/pir/1"},
	}
	r := &recorder{}
	now, clock := testClock(time.Date(2026, 9, 20, 20, 0, 0, 0, time.UTC))
	c := NewCore(cfg, r, now)
	armedBaseline(c)

	// PIR recently tripped -> refuse.
	c.Pir("werkstatt/pir/1", true)
	*clock = clock.Add(10 * time.Second)
	// Reset so the state flows through the trip window check.
	c.Command(CmdArmAway)
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed after recent PIR trip", got)
	}

	// Trip older than the sweep window -> arm succeeds.
	*clock = clock.Add(2 * time.Minute)
	c.Pir("werkstatt/pir/1", false) // PIR clear again
	c.Command(CmdArmAway)
	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want arming after sweep window passed", got)
	}
}

func TestDoorOpenedTriggersPendingThenTriggered(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false) // close during arming -> armed
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}

	*clock = clock.Add(5 * time.Minute)
	c.Door(true)
	if got := c.Snapshot().State; got != StatePending {
		t.Fatalf("state = %s, want pending", got)
	}
	if !HasDeadline(c.Snapshot().EntryDeadline) {
		t.Fatal("entry deadline not set")
	}

	*clock = clock.Add(30 * time.Second)
	c.EntryExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
	if !c.Snapshot().Flashing {
		t.Fatal("flashing not set")
	}
}

func TestFireSkipsEntryDelay(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.Audio("fire_alarm", true)
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered directly", got)
	}
}

func TestFireWhileDisarmedEventsOnly(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	c.Audio("smoke_detector", true)
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if !hasEvent(r, "fire_disarmed") {
		t.Fatalf("events = %v, want fire_disarmed", r.events)
	}
}

func TestPersonReviewTriggers(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.Review("rev-1", "werkstatt", "alert", []string{"person"})
	if got := c.Snapshot().State; got != StatePending {
		t.Fatalf("state = %s, want pending", got)
	}
	// While disarmed (after disarm) reviews are ignored.
	c.Command(CmdDisarm)
	c.Review("rev-2", "werkstatt", "alert", []string{"person"})
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	// Non-person or non-alert reviews are ignored even when armed.
	c.Command(CmdArmAway)
	c.Review("rev-3", "werkstatt", "detection", []string{"dog"})
	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want arming (unrelated review ignored)", got)
	}
	_ = clock
}

func lastAttrs(r *recorder) Attributes {
	return r.attrs[len(r.attrs)-1]
}

func hasEvent(r *recorder, kind string) bool {
	for _, e := range r.events {
		if e == kind {
			return true
		}
	}
	return false
}

// review_id must describe the current alarm event: set by a person review and
// kept only for the entry-delay trigger that follows it. Regression for the
// 2026-10-13 incident, where a stale review_id from an earlier person review
// made the HA push label a door entry-delay alarm as "Person detected".
func TestReviewIDOnlyForPersonTriggers(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.Review("rev-person", "werkstatt", "alert", []string{"person"})
	if got := lastAttrs(r).ReviewID; got != "rev-person" {
		t.Fatalf("review_id after person review = %q, want rev-person", got)
	}

	// The person-triggered entry delay keeps the review id.
	c.EntryExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
	if got := lastAttrs(r).ReviewID; got != "rev-person" {
		t.Fatalf("review_id after person trigger = %q, want rev-person", got)
	}

	// Re-arm clears it, so the following door alarm is not labelled a person.
	c.Command(CmdRearm)
	if got := lastAttrs(r).ReviewID; got != "" {
		t.Fatalf("review_id after rearm = %q, want empty", got)
	}
	c.Door(true)
	c.EntryExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
	if got := lastAttrs(r).ReviewID; got != "" {
		t.Fatalf("review_id after door trigger = %q, want empty", got)
	}
}

// A direct non-person trigger (here: fire audio while a person review is still
// pending) must clear review_id, so no snapshot is attached to it either.
func TestReviewIDClearedByNonPersonTrigger(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.Review("rev-p", "werkstatt", "alert", []string{"person"})
	if got := lastAttrs(r).ReviewID; got != "rev-p" {
		t.Fatalf("review_id after person review = %q, want rev-p", got)
	}

	c.Audio("fire_alarm", true)
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
	if got := lastAttrs(r).ReviewID; got != "" {
		t.Fatalf("review_id after fire trigger = %q, want empty", got)
	}
}

func TestAckSilencesButStaysTriggered(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
	c.Door(true)
	c.EntryExpired()

	c.Command(CmdAck)
	d := c.Snapshot()
	if d.State != StateTriggered {
		t.Fatalf("state = %s, want triggered", d.State)
	}
	if d.Flashing {
		t.Fatal("flashing should be off after ACK")
	}
	if len(r.flashes) == 0 || r.flashes[len(r.flashes)-1] {
		t.Fatal("flash not stopped after ACK")
	}
}

func TestRearmReturnsToArmedAwayWithoutActors(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
	c.Door(true)
	c.EntryExpired()

	c.Command(CmdRearm)
	d := c.Snapshot()
	if d.State != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", d.State)
	}
	if d.Flashing {
		t.Fatal("flashing should be off after REARM")
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence ran %d times, want 0 (REARM must not touch the actors)", r.disarmSeq)
	}
	if HasDeadline(d.ExitDeadline) || HasDeadline(d.EscalationDeadline) || HasDeadline(d.EntryDeadline) {
		t.Fatal("deadlines still set after REARM")
	}
	if HasDeadline(d.TriggeredAt) {
		t.Fatal("TriggeredAt still set after REARM")
	}
}

func TestRearmIgnoredUnlessTriggered(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false) // armed_away, not triggered

	c.Command(CmdRearm)
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away (REARM must be a no-op)", got)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence ran %d times", r.disarmSeq)
	}
}

func TestDisarmFromAnyState(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
	c.Door(true)
	c.EntryExpired()

	c.Command(CmdDisarm)
	d := c.Snapshot()
	if d.State != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", d.State)
	}
	if r.disarmSeq != 1 {
		t.Fatalf("DisarmSequence called %d times, want 1", r.disarmSeq)
	}
	if HasDeadline(d.EntryDeadline) {
		t.Fatal("entry deadline still set")
	}
}

func TestSupervisionCameraLoss(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	// Frigate gone: MQTT offline AND API unreachable.
	c.FrigateAPIUnreachable(true)
	c.FrigateAvailable("offline")
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state changed to %s, want armed_away", got)
	}
	// Fault published silently; the escalation is deferred so a flapping
	// stream cannot spam (decision 2026-09-21).
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("fault not published for frigate loss")
	}

	// After the grace period the loss triggers.
	*clock = clock.Add(31 * time.Second)
	c.FrigateLossExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered after camera loss grace", got)
	}

	// Recovery clears the fault.
	c.FrigateAvailable("online")
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) != 0 {
		t.Fatal("fault not cleared after recovery")
	}
}

// A stale retained frigate/available=offline (e.g. after a broker restart,
// when frigate reconnects without republishing availability) must NOT
// fault or escalate while the stream and API are healthy — this is
// the incident of 2026-09-21 (event storm).
func TestStaleAvailableOfflineIgnored(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.FrigateAvailable("offline") // retained storm delivery
	c.FrigateAvailable("offline") // repeated delivery
	if len(r.faults) > 0 && len(r.faults[len(r.faults)-1]) > 0 {
		t.Fatal("fault published for stale availability")
	}
	*clock = clock.Add(31 * time.Second)
	c.FrigateLossExpired()
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away (no escalation)", got)
	}
}

// Frigate gone for real: API polls fail, then the MQTT availability drops.
func TestCameraLossWhenFrigateGone(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.FrigateAPIUnreachable(true)
	c.FrigateAvailable("offline")
	c.FrigateAvailable("offline") // repeated delivery: still a single fault
	*clock = clock.Add(31 * time.Second)
	c.FrigateLossExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}

	// API comes back: fault clears, timers disarm.
	c.FrigateAPIUnreachable(false)
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) != 0 {
		t.Fatal("fault not cleared after API recovery")
	}
}

// A live stream-process loss is authoritative (API health irrelevant) and
// escalates after the grace period.
func TestStreamLossTriggersDirectly(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.DetectStatus(false)
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("no fault for stream loss")
	}

	*clock = clock.Add(31 * time.Second)
	c.FrigateLossExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered", got)
	}
}

func TestSupervisionCameraLossDisarmedIgnored(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c) // sets frigate online etc.; state stays disarmed
	c.FrigateAvailable("offline")
	d := c.Snapshot()
	if d.State != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", d.State)
	}
	if len(r.faults) > 0 && len(r.faults[len(r.faults)-1]) > 0 {
		t.Fatal("fault published while disarmed")
	}
}

func TestSupervisionBridge(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	c.BridgeState(false)
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("fault not published for bridge loss")
	}

	*clock = clock.Add(5 * time.Minute)
	c.BridgeLossExpired()
	if got := c.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered after bridge grace", got)
	}

	// DISARM resolves the episode; the already-known bridge loss causes no
	// further fault change and no push.
	c.Command(CmdDisarm)
	c.BridgeState(false)
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
}

func TestSensorOfflineRequiresBridgeUp(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)

	// Bridge down: sensor LWT going stale must NOT create a fault.
	c.BridgeState(false)
	c.SensorAvailable("mqtt-gpio-binary-sensor/mqtt-gpio-binary-sensor_shop/status", false)
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("expected no new fault while the bridge is down")
	}

	// Bridge back up + sensor offline -> fault.
	c.BridgeState(true)
	c.SensorAvailable("mqtt-gpio-binary-sensor/mqtt-gpio-binary-sensor_shop/status", false)
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("sensor offline while armed should fault")
	}
}

func TestSecondArmCommandWhileArmingIgnored(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	seqs := r.armSeq
	c.Command(CmdArmAway)
	if c.Snapshot().State != StateArming {
		t.Fatalf("state = %s, want arming", c.Snapshot().State)
	}
	if r.armSeq != seqs {
		t.Fatal("ArmSequence ran twice")
	}
}

func TestRestorePreservesDeadlines(t *testing.T) {
	r := &recorder{}
	c, clock := testCore(t, r)
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
	c.Door(true) // pending
	snap := c.Snapshot()

	// A fresh core loads the persisted state (deadline in the past).
	c2 := NewCore(c.Config(), &recorder{}, func() time.Time { return *clock })
	c2.Restore(snap)
	c2.EntryExpired() // deadline already past -> triggers
	if got := c2.Snapshot().State; got != StateTriggered {
		t.Fatalf("state = %s, want triggered after restore + past entry deadline", got)
	}
}

func TestInitialStateEvidence(t *testing.T) {
	r := &recorder{}
	c, _ := testCore(t, r)
	if got := c.InitialState(false); got != StateDisarmed {
		t.Fatalf("no evidence -> %s, want disarmed", got)
	}
	if got := c.InitialState(true); got != StateArmedAway {
		t.Fatalf("armed evidence -> %s, want armed_away", got)
	}
}

// ---- keypad PIN entry (ADR 0003) -----------------------------------------

func testKeypadCore(into *recorder) (*Core, *time.Time) {
	cfg := config.Config{
		ExitDelay:              60 * time.Second,
		DoorEscalation:         60 * time.Second,
		EntryDelay:             30 * time.Second,
		PreArmSweep:            60 * time.Second,
		SupervisionBridgeDelay: 5 * time.Minute,
		FrigateCameraName:      "werkstatt",
		KeypadEnabled:          true,
		KeypadPIN:              "123456",
		KeypadChannelTopic:     "werkstatt/keypad/channel",
		KeypadChannels:         []string{"2", "3"},
		KeypadLockoutAfter:     3,
		KeypadLockout:          60 * time.Second,
		KeypadLockoutHardAfter: 6,
		KeypadLockoutHard:      5 * time.Minute,
	}
	now, clock := testClock(time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC))
	return NewCore(cfg, into, now), clock
}

// armAwayBaseline arms the alarm and closes the door, leaving it armed_away.
func armAwayBaseline(c *Core) {
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
}

func lastKeypadEvent(r *recorder) map[string]string {
	return lastEventData(r, "keypad")
}

func lastEventData(r *recorder, kind string) map[string]string {
	for i := len(r.events) - 1; i >= 0; i-- {
		if r.events[i] == kind {
			return r.eventData[i]
		}
	}
	return nil
}

func TestKeypadCorrectPINDisarms(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	c.Keypad(KeypadAttempt{PIN: "123456", Device: "pi5", Action: KeypadActionDisarm})

	d := c.Snapshot()
	if d.State != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", d.State)
	}
	if r.disarmSeq != 1 {
		t.Fatalf("DisarmSequence called %d times, want 1", r.disarmSeq)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultOK {
		t.Fatalf("keypad event = %v, want result ok", got)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "ok|disarmed|disarm" {
		t.Fatalf("keypad result = %v, want [ok|disarmed|disarm]", got)
	}
	if !hasEvent(r, "transition") {
		t.Fatal("missing transition event")
	}
}

func TestKeypadCorrectPINClearsEntryDeadline(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)
	c.Door(true) // pending with a 30s entry deadline
	if !HasDeadline(c.Snapshot().EntryDeadline) {
		t.Fatal("entry deadline not set entering pending")
	}

	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})

	d := c.Snapshot()
	if d.State != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", d.State)
	}
	if HasDeadline(d.EntryDeadline) {
		t.Fatal("entry deadline still set after keypad disarm")
	}
}

func TestKeypadWrongPINDeniedWhileArmed(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})

	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away (wrong PIN must not disarm)", got)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence called %d times, want 0", r.disarmSeq)
	}
	if c.keypadFailures != 1 {
		t.Fatalf("failures = %d, want 1", c.keypadFailures)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultDenied || got["failures"] != "1" {
		t.Fatalf("keypad event = %v, want denied with failures 1", got)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "denied|armed_away|disarm" {
		t.Fatalf("keypad result = %v", got)
	}
}

func TestKeypadDisarmedIsIgnoredEvenForWrongPIN(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)

	// The alarm is disarmed: no comparison, no failures, no actors. A wrong
	// PIN and the correct one must both look identical (no PIN oracle).
	c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})

	if c.keypadFailures != 0 {
		t.Fatalf("failures = %d, want 0", c.keypadFailures)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence called %d times, want 0", r.disarmSeq)
	}
	if got := r.keypadRes; len(got) != 2 || got[0] != "ignored|disarmed|disarm" || got[1] != "ignored|disarmed|disarm" {
		t.Fatalf("keypad results = %v, want both ignored", got)
	}
}

func TestKeypadInvalidActionRejected(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	c.Keypad(KeypadAttempt{PIN: "123456"})                // missing action
	c.Keypad(KeypadAttempt{PIN: "123456", Action: "arm"}) // unsupported action

	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if r.disarmSeq != 0 {
		t.Fatalf("DisarmSequence called %d times, want 0", r.disarmSeq)
	}
	if c.keypadFailures != 0 {
		t.Fatalf("failures = %d, want 0 (invalid must not count)", c.keypadFailures)
	}
	if got := r.keypadRes; len(got) != 2 || got[0] != "invalid|armed_away|" || got[1] != "invalid|armed_away|arm" {
		t.Fatalf("keypad results = %v", got)
	}
}

func TestKeypadArmCommandStartsArming(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armedBaseline(c)

	c.Keypad(KeypadAttempt{Device: "shop", Action: KeypadActionArm})

	if got := c.Snapshot().State; got != StateArming {
		t.Fatalf("state = %s, want arming", got)
	}
	if r.armSeq != 1 {
		t.Fatalf("ArmSequence called %d times, want 1", r.armSeq)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultOK || got["action"] != "arm" || got["command"] != KeypadActionArm {
		t.Fatalf("keypad event = %v, want ok/arm with raw command", got)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "ok|arming|arm" {
		t.Fatalf("keypad result = %v, want [ok|arming|arm]", got)
	}
	if got := lastEventData(r, "transition"); got == nil || got["to"] != string(StateArming) || got["source"] != "keypad" {
		t.Fatalf("arming transition = %v, want source keypad", got)
	}
}

func TestKeypadArmCommandIgnoredWhileArmed(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)
	before := r.armSeq

	c.Keypad(KeypadAttempt{Action: KeypadActionArm})

	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if r.armSeq != before {
		t.Fatalf("ArmSequence called %d times, want %d", r.armSeq, before)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "ignored|armed_away|arm" {
		t.Fatalf("keypad result = %v", got)
	}
}

func TestKeypadArmCommandBlockedByPreconditions(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	// No Frigate online and no door state: both arm preconditions fail.

	c.Keypad(KeypadAttempt{Action: KeypadActionArm})

	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if r.armSeq != 0 {
		t.Fatalf("ArmSequence called %d times, want 0", r.armSeq)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "blocked|disarmed|arm" {
		t.Fatalf("keypad result = %v, want [blocked|disarmed|arm]", got)
	}
	if got := lastKeypadEvent(r); got == nil || got["result"] != KeypadResultBlocked {
		t.Fatalf("keypad event = %v, want blocked", got)
	}
	if !hasEvent(r, "arm_failed") {
		t.Fatalf("events = %v, want arm_failed", r.events)
	}
	if got := lastEventData(r, "arm_failed"); got == nil || got["source"] != "keypad" {
		t.Fatalf("arm_failed = %v, want source keypad", got)
	}
	if len(r.faults) == 0 || len(r.faults[len(r.faults)-1]) == 0 {
		t.Fatal("preconditions fault not published")
	}
}

func TestKeypadChannelCommandForwards(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)

	c.Keypad(KeypadAttempt{Device: "shop", Action: "cmd:3-"})

	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
	if len(r.publishes) != 1 {
		t.Fatalf("publishes = %v, want 1", r.publishes)
	}
	p := r.publishes[0]
	if p.topic != "werkstatt/keypad/channel" || p.payload != "3-" || p.qos != 0 || p.retained {
		t.Fatalf("publish = %+v, want 3- on keypad/channel qos0 not retained", p)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "ok|disarmed|cmd:3-" {
		t.Fatalf("keypad result = %v", got)
	}
	if got := lastKeypadEvent(r); got == nil || got["action"] != "cmd:3-" || got["result"] != KeypadResultOK {
		t.Fatalf("keypad event = %v, want cmd:3- ok", got)
	}
}

func TestKeypadChannelCommandIgnoredWhileArmed(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	c.Keypad(KeypadAttempt{Action: "cmd:3-"})

	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}
	if len(r.publishes) != 0 {
		t.Fatalf("publishes = %v, want none while armed", r.publishes)
	}
	if got := r.keypadRes; len(got) != 1 || got[0] != "ignored|armed_away|cmd:3-" {
		t.Fatalf("keypad result = %v", got)
	}
}

func TestKeypadChannelCommandInvalid(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	actions := []string{"cmd:9+", "cmd:1+", "cmd:1*", "cmd:1", "cmd:1-extra", "cmd:"}
	for _, action := range actions {
		c.Keypad(KeypadAttempt{Action: action})
	}
	if len(r.publishes) != 0 {
		t.Fatalf("publishes = %v, want none for invalid channels", r.publishes)
	}
	got := r.keypadRes
	if len(got) != len(actions) {
		t.Fatalf("results = %v, want %d", got, len(actions))
	}
	for i, action := range actions {
		if want := "invalid|disarmed|" + action; got[i] != want {
			t.Fatalf("result[%d] = %q, want %q", i, got[i], want)
		}
	}
}

func TestKeypadDisarmResetsLockout(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	for i := 0; i < 3; i++ {
		c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	}
	if c.keypadFailures != 3 {
		t.Fatalf("failures = %d, want 3", c.keypadFailures)
	}

	// A disarm from another front end clears the keypad lockout.
	c.Command(CmdDisarm)
	if c.keypadFailures != 0 {
		t.Fatalf("failures = %d, want 0 after disarm", c.keypadFailures)
	}
	if HasDeadline(c.keypadLockedUntil) {
		t.Fatal("keypad lockout still set after disarm")
	}

	// Arm again; the correct keypad PIN must not be refused as locked.
	armedBaseline(c)
	c.Command(CmdArmAway)
	c.Door(false)
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed", got)
	}
}

func TestKeypadLockoutAfterThreshold(t *testing.T) {
	r := &recorder{}
	c, clock := testKeypadCore(r)
	armAwayBaseline(c)

	for i := 0; i < 3; i++ {
		c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	}
	if c.keypadFailures != 3 {
		t.Fatalf("failures = %d, want 3", c.keypadFailures)
	}

	// The next attempt is refused without a comparison, even with the right PIN.
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away while locked", got)
	}
	if got := r.keypadRes; got[len(got)-1] != "locked|armed_away|disarm" {
		t.Fatalf("last result = %q, want locked", got[len(got)-1])
	}

	// After the soft lockout expires a wrong PIN is denied again.
	*clock = clock.Add(61 * time.Second)
	c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	if got := r.keypadRes; got[len(got)-1] != "denied|armed_away|disarm" {
		t.Fatalf("after soft lockout: last result = %q, want denied", got[len(got)-1])
	}
}

func TestKeypadHardLockout(t *testing.T) {
	r := &recorder{}
	c, clock := testKeypadCore(r)
	armAwayBaseline(c)

	for i := 0; i < 6; i++ {
		c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
		*clock = clock.Add(61 * time.Second) // clear any soft lockout between failures
	}
	if c.keypadFailures != 6 {
		t.Fatalf("failures = %d, want 6", c.keypadFailures)
	}

	// The hard lockout lasts five minutes; one minute later it still holds.
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})
	if got := r.keypadRes; got[len(got)-1] != "locked|armed_away|disarm" {
		t.Fatalf("last result = %q, want locked", got[len(got)-1])
	}
	if got := c.Snapshot().State; got != StateArmedAway {
		t.Fatalf("state = %s, want armed_away", got)
	}

	*clock = clock.Add(5 * time.Minute)
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})
	if got := c.Snapshot().State; got != StateDisarmed {
		t.Fatalf("state = %s, want disarmed after hard lockout expiry", got)
	}
}

func TestKeypadSuccessResetsFailures(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)
	armAwayBaseline(c)

	c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	c.Keypad(KeypadAttempt{PIN: "000000", Action: KeypadActionDisarm})
	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})
	if c.keypadFailures != 0 {
		t.Fatalf("failures = %d, want 0 after success", c.keypadFailures)
	}
}

func TestKeypadDisabledIgnoresAttempts(t *testing.T) {
	r := &recorder{}
	cfg := config.Config{KeypadEnabled: false}
	c := NewCore(cfg, r, nil)

	c.Keypad(KeypadAttempt{PIN: "123456", Action: KeypadActionDisarm})

	if len(r.events) != 0 || len(r.keypadRes) != 0 {
		t.Fatalf("events = %v results = %v, want none when disabled", r.events, r.keypadRes)
	}
}

func TestKeypadAvailabilityAttribute(t *testing.T) {
	r := &recorder{}
	c, _ := testKeypadCore(r)

	if got := c.keypadAttribute(); got != "unknown" {
		t.Fatalf("initial keypad attribute = %q, want unknown", got)
	}
	c.KeypadAvailable(true)
	if got := lastAttrs(r); got.Keypad != "online" {
		t.Fatalf("keypad attribute = %q, want online", got.Keypad)
	}
	c.KeypadAvailable(false)
	if got := lastAttrs(r); got.Keypad != "offline" {
		t.Fatalf("keypad attribute = %q, want offline", got.Keypad)
	}
}
