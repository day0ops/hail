package code

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
)

func TestGenerateUsesAlphabet(t *testing.T) {
	for range 1000 {
		c, err := Generate(rand.Reader)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if len(c) != Length {
			t.Fatalf("code %q: want length %d", c, Length)
		}
		for _, r := range c {
			if !strings.ContainsRune(Alphabet, r) {
				t.Fatalf("code %q has %q outside the alphabet", c, r)
			}
		}
	}
}

func TestGenerateIsUnbiased(t *testing.T) {
	// Bytes at or above the largest multiple of len(Alphabet) must be
	// rejected, not folded onto the first letters.
	src := bytes.NewReader(append(bytes.Repeat([]byte{255}, 8), 0, 1, 2, 3, 4, 5))
	c, err := Generate(src)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if c != Alphabet[:Length] {
		t.Fatalf("want %q, got %q", Alphabet[:Length], c)
	}
}

func TestNormalize(t *testing.T) {
	if got := Normalize(" abc234 "); got != "ABC234" {
		t.Fatalf("want ABC234, got %q", got)
	}
}
