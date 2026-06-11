package fixtures

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

// SCRAMIterations matches the PostgreSQL default used by the pin's verifiers.
const SCRAMIterations = 4096

// NewSCRAMVerifier derives a stored SCRAM-SHA-256 verifier in the wire format shared by
// pg_authid, the proxy and PgBouncer auth_file (pin: proxy/src/scram/secret.rs):
//
//	SCRAM-SHA-256$<iterations>:<salt_b64>$<StoredKey_b64>:<ServerKey_b64>
//
// The derivation chain (RFC 5802): SaltedPassword = PBKDF2-HMAC-SHA256(password, salt, iter, 32);
// StoredKey = SHA256(HMAC(SaltedPassword, "Client Key")); ServerKey = HMAC(SaltedPassword, "Server Key").
// Correctness oracles: a golden cross-impl vector (scram_test.go, computed by Python) + a real
// proxy/PG SCRAM handshake against this verifier (live smoke 0.6/0.7).
//
// NOTE: password is used as-is (no SASLprep). PostgreSQL/libpq apply SASLprep, so non-ASCII
// passwords would derive a verifier real clients can't match — keep test passwords ASCII (the
// production password path, when it exists, must add SASLprep — flagged for the 1.5 SCRAM chain).
func NewSCRAMVerifier(password string, salt []byte) (string, error) {
	if len(salt) == 0 {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return "", fmt.Errorf("generate salt: %w", err)
		}
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, SCRAMIterations, 32)
	if err != nil {
		return "", fmt.Errorf("pbkdf2: %w", err)
	}
	ckMac := hmac.New(sha256.New, salted)
	ckMac.Write([]byte("Client Key"))
	clientKey := ckMac.Sum(nil)
	storedKey := sha256.Sum256(clientKey)
	skMac := hmac.New(sha256.New, salted)
	skMac.Write([]byte("Server Key"))
	serverKey := skMac.Sum(nil)

	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s",
		SCRAMIterations, b64(salt), b64(storedKey[:]), b64(serverKey)), nil
}
