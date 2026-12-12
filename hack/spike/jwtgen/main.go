// Command jwtgen is a test-only tool for the Hail spike. It signs RS256
// JWTs with a fixed, committed test key (hack/spike/jwtgen/testdata) so the
// spike's check scripts can mint rider/ops tokens without a running identity
// provider. The same key's JWKS (jwtgen -jwks) is baked into the jwks nginx
// ConfigMap served from spike-app, so kgateway/Istio can validate what this
// tool signs.
//
// Usage:
//
//	jwtgen -sub <id> -tier <tier> -roles <csv> -exp <duration>
//	jwtgen -jwks
package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"strings"
	"time"
)

//go:embed testdata/spike-insecure-test-key.pem
var testKeyPEM []byte

// keyID is the JWKS "kid" for the spike's single, fixed test key.
const keyID = "spike-test-key-1"

// issuer is the localhost:8080 issuer shared by every spike-minted token.
const issuer = "http://localhost:8080/auth/realms/spike"

func loadPrivateKey() *rsa.PrivateKey {
	block, _ := pem.Decode(testKeyPEM)
	if block == nil {
		log.Fatal("jwtgen: could not decode embedded test key PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		log.Fatalf("jwtgen: parsing embedded test key: %v", err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		log.Fatal("jwtgen: embedded test key is not an RSA key")
	}
	return rsaKey
}

func base64URL(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// jwks renders the RFC 7517 JSON Web Key Set for the public half of the
// spike's test key, for the jwks ConfigMap to serve.
func jwks(pub *rsa.PublicKey) string {
	n := base64URL(pub.N.Bytes())
	e := base64URL(big.NewInt(int64(pub.E)).Bytes())

	doc := map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": keyID,
				"n":   n,
				"e":   e,
			},
		},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		log.Fatalf("jwtgen: marshaling JWKS: %v", err)
	}
	return string(out)
}

func signJWT(key *rsa.PrivateKey, sub, tier string, roles []string, exp time.Duration) string {
	now := time.Now()

	header := map[string]any{
		"alg": "RS256",
		"typ": "JWT",
		"kid": keyID,
	}
	claims := map[string]any{
		"iss": issuer,
		"sub": sub,
		"iat": now.Unix(),
		"exp": now.Add(exp).Unix(),
	}
	if tier != "" {
		claims["tier"] = tier
	}
	if len(roles) > 0 {
		claims["roles"] = roles
	}

	headerJSON, err := json.Marshal(header)
	if err != nil {
		log.Fatalf("jwtgen: marshaling header: %v", err)
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		log.Fatalf("jwtgen: marshaling claims: %v", err)
	}

	signingInput := base64URL(headerJSON) + "." + base64URL(claimsJSON)

	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		log.Fatalf("jwtgen: signing: %v", err)
	}

	return signingInput + "." + base64URL(sig)
}

func main() {
	sub := flag.String("sub", "", "rider/ops subject id (required unless -jwks)")
	tier := flag.String("tier", "", "rider tier claim, e.g. standard, beta")
	rolesCSV := flag.String("roles", "", "comma-separated roles claim, e.g. ops")
	expStr := flag.String("exp", "1h", "token lifetime from now, e.g. 1h, -1h for an already-expired token")
	printJWKS := flag.Bool("jwks", false, "print the JWKS for the embedded test key and exit")
	flag.Parse()

	key := loadPrivateKey()

	if *printJWKS {
		fmt.Println(jwks(&key.PublicKey))
		return
	}

	if *sub == "" {
		fmt.Fprintln(os.Stderr, "jwtgen: -sub is required")
		flag.Usage()
		os.Exit(2)
	}

	exp, err := time.ParseDuration(*expStr)
	if err != nil {
		log.Fatalf("jwtgen: invalid -exp %q: %v", *expStr, err)
	}

	var roles []string
	if *rolesCSV != "" {
		for _, r := range strings.Split(*rolesCSV, ",") {
			r = strings.TrimSpace(r)
			if r != "" {
				roles = append(roles, r)
			}
		}
	}

	fmt.Println(signJWT(key, *sub, *tier, roles, exp))
}
