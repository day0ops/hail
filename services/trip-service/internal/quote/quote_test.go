package quote

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
)

func testSigner(t *testing.T) *Signer {
	t.Helper()
	s, err := NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return s
}

func testClaims(now time.Time) Claims {
	return Claims{
		RiderID:        "rider-1",
		RiderTier:      "standard",
		Pickup:         events.Place{Lat: 37.77, Lng: -122.42, Label: "Pickup"},
		Dropoff:        events.Place{Lat: 37.78, Lng: -122.41, Label: "Dropoff"},
		FareCents:      1234,
		Currency:       "USD",
		PricingVersion: "v1",
		ExpiresAt:      now.Add(2 * time.Minute),
	}
}

// TestSignVerifyRoundTrip checks that Verify reproduces claims signed by
// Sign, within expiry.
func TestSignVerifyRoundTrip(t *testing.T) {
	s := testSigner(t)
	now := time.Now().UTC()
	want := testClaims(now)

	token, err := s.Sign(want)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	got, err := s.Verify(token, now)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got != want {
		t.Errorf("Verify = %+v, want %+v", got, want)
	}
}

// TestVerifyTamperedSignature checks that flipping a byte in the token's
// signature part gives ErrInvalid.
func TestVerifyTamperedSignature(t *testing.T) {
	s := testSigner(t)
	now := time.Now().UTC()
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	tampered := replaceLastChar(t, token)
	if _, err := s.Verify(tampered, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("Verify(tampered) error = %v, want ErrInvalid", err)
	}
}

// TestVerifyRejectsNonCanonicalSignature checks that a signature whose last
// character differs only in base64's unused trailing bits gives ErrInvalid:
// a lenient decoder maps both spellings to the same MAC.
func TestVerifyRejectsNonCanonicalSignature(t *testing.T) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	s := testSigner(t)
	now := time.Now().UTC()
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// A 32-byte MAC is 43 characters; the last one carries 2 unused bits.
	last := strings.IndexByte(alphabet, token[len(token)-1])
	variant := token[:len(token)-1] + string(alphabet[last^1])
	if _, err := s.Verify(variant, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("Verify(non-canonical) error = %v, want ErrInvalid", err)
	}
}

// TestVerifyRejectsInsertedLineBreaks checks that CR/LF inserted into either
// token part gives ErrInvalid: Go's base64 decoders skip those bytes. The
// claims case is defence in depth (the signature covers the claims string);
// the signature case matters because the MAC does not cover the signature's
// own encoding.
func TestVerifyRejectsInsertedLineBreaks(t *testing.T) {
	s := testSigner(t)
	now := time.Now().UTC()
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	claims, sig, _ := strings.Cut(token, ".")

	for name, variant := range map[string]string{
		"claims":    claims[:10] + "\r\n" + claims[10:] + "." + sig,
		"signature": claims + "." + sig[:10] + "\r\n" + sig[10:],
	} {
		if _, err := s.Verify(variant, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("Verify(CRLF in %s) error = %v, want ErrInvalid", name, err)
		}
	}
}

// TestVerifyExpired checks that a now after ExpiresAt gives ErrExpired for
// an otherwise authentic token.
func TestVerifyExpired(t *testing.T) {
	s := testSigner(t)
	now := time.Now().UTC()
	token, err := s.Sign(testClaims(now))
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	after := now.Add(3 * time.Minute)
	if _, err := s.Verify(token, after); !errors.Is(err, ErrExpired) {
		t.Errorf("Verify(after expiry) error = %v, want ErrExpired", err)
	}
}

// TestVerifyMalformed checks that tokens with the wrong shape are rejected
// with ErrInvalid: wrong part count, bad base64, and bad JSON.
func TestVerifyMalformed(t *testing.T) {
	s := testSigner(t)
	now := time.Now().UTC()

	cases := map[string]string{
		"no dot":        "not-a-token",
		"too many dots": "a.b.c",
		"bad base64":    "not-base64!!!." + "also-bad!!!",
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Verify(token, now); !errors.Is(err, ErrInvalid) {
				t.Errorf("Verify(%q) error = %v, want ErrInvalid", token, err)
			}
		})
	}

	// A correctly signed token whose claims part isn't JSON at all: the
	// signature checks out, so this exercises the post-signature decode
	// failure path, not a signature mismatch.
	encodedBad := base64.RawURLEncoding.EncodeToString([]byte("not json"))
	sig := s.sign(encodedBad)
	badJSONToken := encodedBad + "." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := s.Verify(badJSONToken, now); !errors.Is(err, ErrInvalid) {
		t.Errorf("Verify(bad json claims) error = %v, want ErrInvalid", err)
	}
}

// TestNewSignerRejectsShortKey checks that a key under 32 bytes is rejected
// at construction.
func TestNewSignerRejectsShortKey(t *testing.T) {
	if _, err := NewSigner([]byte("short")); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewSigner(short key) error = %v, want ErrInvalid", err)
	}
}

// replaceLastChar replaces token's final character with a different valid
// base64url character, which changes the decoded signature bytes without
// changing the token's part count or shape.
func replaceLastChar(t *testing.T, token string) string {
	t.Helper()
	b := []byte(token)
	last := b[len(b)-1]
	// Swap to a different valid base64url character.
	if last == 'A' {
		b[len(b)-1] = 'B'
	} else {
		b[len(b)-1] = 'A'
	}
	return string(b)
}
