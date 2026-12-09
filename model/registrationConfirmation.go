package model

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const registrationConfirmationPrefix = "rc1."
const registrationConfirmationLifetime = 24 * time.Hour
const maxRegistrationConfirmationSize = 16384

var errRegistrationConfirmation = errors.New("invalid registration confirmation")

// registrationConfirmationCipher derives a purpose-specific key from the domain
// master key. Never reuse the vault key directly for a different protocol.
func registrationConfirmationCipher(masterKey, domainID string) (cipher.AEAD, error) {
	key, err := hex.DecodeString(masterKey)
	if err != nil || len(key) != 32 || domainID == "" {
		return nil, errRegistrationConfirmation
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("emissary/registration-confirmation/v1\x00" + domainID))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, errRegistrationConfirmation
	}
	// Use the existing vault nonce generator and the same standard GCM wire layout.
	return cipher.NewGCM(block)
}

// SealConfirmation encrypts all registration claims, including optional
// credentials. A URL recipient can redeem a token, but cannot read its claims.
func (txn RegistrationTxn) SealConfirmation(masterKey, domainID string, now time.Time) (string, error) {
	aead, err := registrationConfirmationCipher(masterKey, domainID)
	if err != nil {
		return "", errRegistrationConfirmation
	}
	claims := txn.Claims()
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(registrationConfirmationLifetime).Unix()
	plaintext, err := json.Marshal(claims)
	if err != nil {
		return "", errRegistrationConfirmation
	}
	nonce, err := newNonce(aead)
	if err != nil {
		return "", errRegistrationConfirmation
	}
	sealed := aead.Seal(nil, nonce, plaintext, []byte(registrationConfirmationPrefix+domainID))
	sealed = append(nonce, sealed...)
	result := registrationConfirmationPrefix + base64.RawURLEncoding.EncodeToString(sealed)
	if len(result) > maxRegistrationConfirmationSize {
		return "", errRegistrationConfirmation
	}
	return result, nil
}

// OpenRegistrationConfirmation rejects legacy signed-only links, malformed
// ciphertext, cross-domain tokens, and expired or future-issued confirmations.
// The normal registration service still validates the current signup policy.
func OpenRegistrationConfirmation(token, masterKey, domainID string, now time.Time) (RegistrationTxn, error) {
	if len(token) > maxRegistrationConfirmationSize || !strings.HasPrefix(token, registrationConfirmationPrefix) {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	aead, err := registrationConfirmationCipher(masterKey, domainID)
	if err != nil {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(token, registrationConfirmationPrefix))
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	nonce, ciphertext := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(registrationConfirmationPrefix+domainID))
	if err != nil {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	var claims jwt.MapClaims
	if json.Unmarshal(plaintext, &claims) != nil {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	issued, err := claims.GetIssuedAt()
	if err != nil || issued == nil || issued.Time.After(now) {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	expires, err := claims.GetExpirationTime()
	if err != nil || expires == nil || !now.Before(expires.Time) || !expires.Time.Equal(issued.Time.Add(registrationConfirmationLifetime)) {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	txn := ParseRegistrationFromClaims(claims)
	if !txn.IsValid("") {
		return RegistrationTxn{}, errRegistrationConfirmation
	}
	return txn, nil
}
