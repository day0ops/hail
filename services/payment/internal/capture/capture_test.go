package capture

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

type fakeCharger struct {
	calls int
	ref   string
	err   error
	gotID string
	gotAm int64
}

func (f *fakeCharger) Charge(_ context.Context, tripID string, amount int64, _ string) (string, error) {
	f.calls++
	f.gotID, f.gotAm = tripID, amount
	return f.ref, f.err
}

type appended struct {
	subject string
	seq     uint64
	env     events.Envelope
}

type fakeStore struct {
	got []appended
	err error
}

// Append mimics expected-sequence 0 semantics: a subject that already holds
// an event conflicts.

func (f *fakeStore) Append(_ context.Context, subject string, seq uint64, e events.Envelope) (uint64, error) {
	if f.err != nil {
		return 0, f.err
	}
	for _, a := range f.got {
		if a.subject == subject && seq == 0 {
			return 0, natsx.ErrConflict
		}
	}
	f.got = append(f.got, appended{subject, seq, e})
	return uint64(len(f.got)), nil
}

func completed(t *testing.T, fare int64, at time.Time) events.Envelope {
	t.Helper()
	e, err := events.New("trip-1", 5, events.TripCompleted, events.TripCompletedData{
		Summary: events.TripSummary{FareCents: fare, Currency: "USD"},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func newCapturer(ch *fakeCharger, st *fakeStore, now time.Time) *Capturer {
	return &Capturer{Charger: ch, Store: st, Clock: func() time.Time { return now }, Window: DefaultWindow}
}

func TestStep_Captured(t *testing.T) {
	ch, st := &fakeCharger{ref: "ch_1"}, &fakeStore{}
	out := newCapturer(ch, st, t0).Step(context.Background(), completed(t, 1250, t0), 1)

	if !out.Done || out.Result != ResultCaptured {
		t.Fatalf("outcome = %+v", out)
	}
	if ch.gotID != "trip-1" || ch.gotAm != 1250 {
		t.Errorf("charge = %s %d", ch.gotID, ch.gotAm)
	}
	if len(st.got) != 1 {
		t.Fatalf("appended %d events", len(st.got))
	}
	a := st.got[0]
	if a.subject != natsx.PaymentSubject("trip-1") || a.seq != 0 || a.env.Type != events.PaymentCaptured || a.env.Version != 1 || a.env.AggregateID != "trip-1" {
		t.Errorf("append = %+v", a)
	}
	d, _ := events.Decode[events.PaymentCapturedData](a.env)
	if d != (events.PaymentCapturedData{AmountCents: 1250, Currency: "USD", ProviderRef: "ch_1"}) {
		t.Errorf("data = %+v", d)
	}
}

func TestStep_InvalidFare(t *testing.T) {
	for _, fare := range []int64{0, -10} {
		ch, st := &fakeCharger{}, &fakeStore{}
		out := newCapturer(ch, st, t0).Step(context.Background(), completed(t, fare, t0), 1)
		if !out.Done || out.Result != ResultFailed || ch.calls != 0 {
			t.Fatalf("fare %d: outcome %+v, charges %d", fare, out, ch.calls)
		}
		assertFailed(t, st, ReasonInvalidAmount)
	}
}

func TestStep_Rejected(t *testing.T) {
	ch, st := &fakeCharger{err: ErrRejected}, &fakeStore{}
	out := newCapturer(ch, st, t0).Step(context.Background(), completed(t, 100, t0), 1)
	if !out.Done || out.Result != ResultFailed {
		t.Fatalf("outcome = %+v", out)
	}
	assertFailed(t, st, ReasonProviderRejected)
}

func TestStep_ProviderErrorRetriesWithinWindow(t *testing.T) {
	want := map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 5 * time.Second, 10: 5 * time.Second}
	for attempt, delay := range want {
		ch, st := &fakeCharger{err: errors.New("503")}, &fakeStore{}
		now := t0.Add(DefaultWindow) // exactly at the deadline still retries
		out := newCapturer(ch, st, now).Step(context.Background(), completed(t, 100, t0), attempt)
		if out.Done || out.RetryAfter != delay || len(st.got) != 0 {
			t.Errorf("attempt %d: outcome %+v, appended %d", attempt, out, len(st.got))
		}
	}
}

func TestStep_ProviderErrorAfterWindowFails(t *testing.T) {
	ch, st := &fakeCharger{err: errors.New("503")}, &fakeStore{}
	now := t0.Add(DefaultWindow + time.Second)
	out := newCapturer(ch, st, now).Step(context.Background(), completed(t, 100, t0), 9)
	if !out.Done || out.Result != ResultFailed {
		t.Fatalf("outcome = %+v", out)
	}
	assertFailed(t, st, ReasonProviderUnavailable)
}

func TestStep_ConflictIsAlreadyRecorded(t *testing.T) {
	ch, st := &fakeCharger{ref: "ch_1"}, &fakeStore{err: natsx.ErrConflict}
	out := newCapturer(ch, st, t0).Step(context.Background(), completed(t, 100, t0), 1)
	if !out.Done || out.Result != ResultRecorded {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestStep_AppendErrorRetries(t *testing.T) {
	ch, st := &fakeCharger{ref: "ch_1"}, &fakeStore{err: errors.New("nats down")}
	out := newCapturer(ch, st, t0).Step(context.Background(), completed(t, 100, t0), 2)
	if out.Done || out.RetryAfter != 2*time.Second {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestStep_BadPayloadIsPoison(t *testing.T) {
	env := completed(t, 100, t0)
	env.Data = []byte(`{"summary":`)
	out := newCapturer(&fakeCharger{}, &fakeStore{}, t0).Step(context.Background(), env, 1)
	if !out.Done || out.Result != ResultPoison {
		t.Fatalf("outcome = %+v", out)
	}
}

func assertFailed(t *testing.T, st *fakeStore, reason string) {
	t.Helper()
	if len(st.got) != 1 || st.got[0].env.Type != events.PaymentFailed || st.got[0].seq != 0 || st.got[0].subject != natsx.PaymentSubject("trip-1") {
		t.Fatalf("appended = %+v", st.got)
	}
	d, _ := events.Decode[events.PaymentFailedData](st.got[0].env)
	if d.Reason != reason {
		t.Errorf("reason = %q, want %q", d.Reason, reason)
	}
}

func TestStep_SameEventTwiceCapturesOnce(t *testing.T) {
	ch, st := &fakeCharger{ref: "ch_1"}, &fakeStore{}
	c := newCapturer(ch, st, t0)
	env := completed(t, 1250, t0)

	first := c.Step(context.Background(), env, 1)
	second := c.Step(context.Background(), env, 2)
	if !first.Done || first.Result != ResultCaptured || !second.Done || second.Result != ResultRecorded {
		t.Fatalf("outcomes = %+v, %+v", first, second)
	}
	if len(st.got) != 1 || st.got[0].env.Type != events.PaymentCaptured {
		t.Fatalf("appended = %+v", st.got)
	}
}

func TestStep_CapturedThenFailedRaceKeepsFirst(t *testing.T) {
	st := &fakeStore{}
	env := completed(t, 100, t0)

	ok := newCapturer(&fakeCharger{ref: "ch_1"}, st, t0)
	late := newCapturer(&fakeCharger{err: errors.New("503")}, st, t0.Add(DefaultWindow+time.Second))
	if out := ok.Step(context.Background(), env, 1); out.Result != ResultCaptured {
		t.Fatalf("outcome = %+v", out)
	}
	if out := late.Step(context.Background(), env, 9); !out.Done || out.Result != ResultRecorded {
		t.Fatalf("outcome = %+v", out)
	}
	if len(st.got) != 1 || st.got[0].env.Type != events.PaymentCaptured {
		t.Fatalf("appended = %+v", st.got)
	}
}

func TestStep_ZeroOccurredAtStartsWindowNow(t *testing.T) {
	ch, st := &fakeCharger{err: errors.New("503")}, &fakeStore{}
	env := completed(t, 100, t0)
	env.OccurredAt = time.Time{}
	out := newCapturer(ch, st, t0).Step(context.Background(), env, 1)
	if out.Done || len(st.got) != 0 {
		t.Fatalf("outcome %+v, appended %d", out, len(st.got))
	}
}
