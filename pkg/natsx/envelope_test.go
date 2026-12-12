package natsx_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
)

// fakeMsg is a jetstream.Msg carrying only a subject and a payload.
type fakeMsg struct {
	jetstream.Msg
	subject string
	data    []byte
}

func (m fakeMsg) Subject() string      { return m.subject }
func (m fakeMsg) Data() []byte         { return m.data }
func (m fakeMsg) Headers() nats.Header { return nats.Header{} }

func envelopeMsg(t *testing.T, subject, aggregateID string) fakeMsg {
	t.Helper()
	e, err := events.New(aggregateID, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return fakeMsg{subject: subject, data: data}
}

// TestEnvelopeFromMsgSubjectMatches checks that an envelope whose
// AggregateID matches its subject's id token decodes, on both trip and
// payment subjects.
func TestEnvelopeFromMsgSubjectMatches(t *testing.T) {
	for _, subject := range []string{natsx.TripSubject("t1"), natsx.PaymentSubject("t1")} {
		e, _, err := natsx.EnvelopeFromMsg(envelopeMsg(t, subject, "t1"))
		if err != nil {
			t.Fatalf("EnvelopeFromMsg(%s): %v", subject, err)
		}
		if e.AggregateID != "t1" {
			t.Errorf("AggregateID = %q, want t1", e.AggregateID)
		}
	}
}

// TestEnvelopeFromMsgSubjectMismatch checks that an envelope filed under
// another aggregate's subject is rejected, so a consumer never applies it to
// the wrong trip.
func TestEnvelopeFromMsgSubjectMismatch(t *testing.T) {
	_, _, err := natsx.EnvelopeFromMsg(envelopeMsg(t, natsx.TripSubject("t2"), "t1"))
	if !errors.Is(err, natsx.ErrSubjectMismatch) {
		t.Fatalf("EnvelopeFromMsg error = %v, want ErrSubjectMismatch", err)
	}
}
