// Package code owns the join code: a short code in the join KV bucket that
// guests present to join, readable and rotatable by ops.
package code

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// Alphabet leaves out letters and digits that read alike (I, L, O, 0, 1).
	Alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	// Length is the number of characters in a code.
	Length = 6
	// Key is the code's key in the join bucket.
	Key = "code"
)

// Generate returns a random code of Length characters from Alphabet, read
// from src without modulo bias.
func Generate(src io.Reader) (string, error) {
	// Bytes at or above limit would favour the alphabet's first letters.
	limit := byte(256 - 256%len(Alphabet))
	out := make([]byte, 0, Length)
	buf := make([]byte, 1)
	for len(out) < Length {
		if _, err := io.ReadFull(src, buf); err != nil {
			return "", fmt.Errorf("code: read random: %w", err)
		}
		if buf[0] >= limit {
			continue
		}
		out = append(out, Alphabet[int(buf[0])%len(Alphabet)])
	}
	return string(out), nil
}

// Normalize trims and upper-cases a submitted code, so a hand-typed code
// matches.
func Normalize(c string) string {
	return strings.ToUpper(strings.TrimSpace(c))
}

// Store keeps the current code in a KV bucket under Key.
type Store struct {
	KV jetstream.KeyValue
}

// Ensure creates a code if none exists yet and returns the current one.
func (s *Store) Ensure(ctx context.Context) (string, error) {
	c, err := Generate(rand.Reader)
	if err != nil {
		return "", err
	}
	if _, err := s.KV.Create(ctx, Key, []byte(c)); err == nil {
		return c, nil
	} else if !errors.Is(err, jetstream.ErrKeyExists) {
		return "", fmt.Errorf("code: create: %w", err)
	}
	return s.Get(ctx)
}

// Get returns the current code.
func (s *Store) Get(ctx context.Context) (string, error) {
	e, err := s.KV.Get(ctx, Key)
	if err != nil {
		return "", fmt.Errorf("code: get: %w", err)
	}
	return string(e.Value()), nil
}

// Rotate replaces the code with a new one, which it returns. The old code
// stops working immediately.
func (s *Store) Rotate(ctx context.Context) (string, error) {
	c, err := Generate(rand.Reader)
	if err != nil {
		return "", err
	}
	if _, err := s.KV.Put(ctx, Key, []byte(c)); err != nil {
		return "", fmt.Errorf("code: put: %w", err)
	}
	return c, nil
}

// Check reports whether submitted, normalized, is the current code.
func (s *Store) Check(ctx context.Context, submitted string) (bool, error) {
	current, err := s.Get(ctx)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare([]byte(Normalize(submitted)), []byte(current)) == 1, nil
}
