// Package events holds the event envelope and payload types shared by every
// Hail service that appends to or reads from the RIDES stream.
package events

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"
)

// Envelope is the JSON shape of every event appended to the RIDES stream.
// Type carries one of the event type constants, and Data holds
// the type-specific payload, decoded with Decode.
type Envelope struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	AggregateID string          `json:"aggregateId"`
	Version     uint64          `json:"version"`
	OccurredAt  time.Time       `json:"occurredAt"`
	Data        json.RawMessage `json:"data"`
}

// New builds an Envelope for aggregateID at version, with typ identifying
// the payload shape data marshals to. ID is a random UUIDv4, and
// OccurredAt is now converted to UTC.
func New(aggregateID string, version uint64, typ string, data any, now time.Time) (Envelope, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return Envelope{}, fmt.Errorf("events: marshal %s data: %w", typ, err)
	}
	id, err := newUUID()
	if err != nil {
		return Envelope{}, fmt.Errorf("events: generate id: %w", err)
	}
	return Envelope{
		ID:          id,
		Type:        typ,
		AggregateID: aggregateID,
		Version:     version,
		OccurredAt:  now.UTC(),
		Data:        raw,
	}, nil
}

// Decode unmarshals e's Data into a value of type T.
func Decode[T any](e Envelope) (T, error) {
	var v T
	if err := json.Unmarshal(e.Data, &v); err != nil {
		return v, fmt.Errorf("events: decode %s data: %w", e.Type, err)
	}
	return v, nil
}

// MsgID returns the deterministic Nats-Msg-Id for e, used as a second line
// of dedupe alongside the stream's per-subject sequence.
func MsgID(e Envelope) string {
	return fmt.Sprintf("%s-%s-%d", e.AggregateID, e.Type, e.Version)
}

// newUUID returns a random UUIDv4 using only crypto/rand, so events doesn't
// pull in a UUID dependency for this one field.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
