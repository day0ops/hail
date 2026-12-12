// Package quote mints and verifies signed quote tokens: the HMAC-signed
// claims trip-service hands a rider after calling pricing, so booking a ride
// presents the token and the fare the rider saw is the fare that gets
// booked.
package quote

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// minKeyBytes is the shortest HMAC key NewSigner accepts, matching the
// 256-bit output of HMAC-SHA256.
const minKeyBytes = 32

// ErrInvalid is returned by Verify when a token is malformed, has a bad
// signature, or the Signer's key is too short to be trusted. It is also
// returned by Sign when the Signer's key is too short.
var ErrInvalid = errors.New("quote: invalid token")

// ErrExpired is returned by Verify when a token's signature checks out but
// now is after its ExpiresAt.
var ErrExpired = errors.New("quote: expired token")

// Claims is the fare a rider was quoted, signed into a token so the booking
// call can re-present exactly what pricing returned. RiderID is compared by
// the booking handler (not this package) against the caller's identity, so
// a token issued to one rider can't be used to book for another.
type Claims struct {
	RiderID        string       `json:"riderId"`
	RiderTier      string       `json:"riderTier"`
	Pickup         events.Place `json:"pickup"`
	Dropoff        events.Place `json:"dropoff"`
	FareCents      int64        `json:"fareCents"`
	Currency       string       `json:"currency"`
	PricingVersion string       `json:"pricingVersion"`
	ExpiresAt      time.Time    `json:"expiresAt"`
}

// Signer signs and verifies quote tokens with a shared HMAC-SHA256 key.
type Signer struct {
	Key []byte
}

// NewSigner builds a Signer from key, rejecting a key shorter than 32 bytes
// since it would make the HMAC trivially brute-forceable.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < minKeyBytes {
		return nil, fmt.Errorf("%w: key must be at least %d bytes", ErrInvalid, minKeyBytes)
	}
	return &Signer{Key: key}, nil
}

// Sign returns a token encoding c: base64url(json(c)) + "." +
// base64url(HMAC-SHA256 of that encoded claims, keyed by s.Key).
func (s *Signer) Sign(c Claims) (string, error) {
	if len(s.Key) < minKeyBytes {
		return "", fmt.Errorf("%w: key must be at least %d bytes", ErrInvalid, minKeyBytes)
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("quote: marshal claims: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(data)
	sig := s.sign(encoded)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Verify checks token's signature and expiry, returning its Claims. It
// returns ErrInvalid for a malformed token, a bad signature, or a key too
// short to trust, and ErrExpired only once the signature has already been
// confirmed authentic, so an attacker can't learn a token is well-formed by
// watching for an expiry response. A token is still valid at exactly
// ExpiresAt; it expires the instant now is after it.
func (s *Signer) Verify(token string, now time.Time) (Claims, error) {
	if len(s.Key) < minKeyBytes {
		return Claims{}, fmt.Errorf("%w: key must be at least %d bytes", ErrInvalid, minKeyBytes)
	}

	encoded, encodedSig, ok := splitToken(token)
	if !ok {
		return Claims{}, fmt.Errorf("%w: malformed token", ErrInvalid)
	}

	gotSig, err := decodeCanonical(encodedSig)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: malformed signature: %v", ErrInvalid, err)
	}
	wantSig := s.sign(encoded)
	if !hmac.Equal(gotSig, wantSig) {
		return Claims{}, fmt.Errorf("%w: signature mismatch", ErrInvalid)
	}

	data, err := decodeCanonical(encoded)
	if err != nil {
		return Claims{}, fmt.Errorf("%w: malformed claims: %v", ErrInvalid, err)
	}
	var c Claims
	if err := json.Unmarshal(data, &c); err != nil {
		return Claims{}, fmt.Errorf("%w: malformed claims: %v", ErrInvalid, err)
	}

	if now.After(c.ExpiresAt) {
		return Claims{}, fmt.Errorf("%w: expired at %s", ErrExpired, c.ExpiresAt)
	}
	return c, nil
}

// decodeCanonical decodes unpadded base64url, accepting only the one
// spelling Sign produces so a token can't be altered without invalidating
// it. A lenient decoder skips CR and LF and ignores non-zero trailing bits;
// the round trip rejects both.
func decodeCanonical(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if base64.RawURLEncoding.EncodeToString(b) != s {
		return nil, errors.New("non-canonical base64")
	}
	return b, nil
}

// splitToken splits token into its two dot-separated parts, rejecting
// anything with a part count other than 2.
func splitToken(token string) (encoded, encodedSig string, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// sign returns the HMAC-SHA256 of encodedClaims keyed by s.Key.
func (s *Signer) sign(encodedClaims string) []byte {
	mac := hmac.New(sha256.New, s.Key)
	mac.Write([]byte(encodedClaims))
	return mac.Sum(nil)
}
