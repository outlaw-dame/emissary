package model

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRegistrationConfirmation(t *testing.T) {
	key := strings.Repeat("ab", 32)
	domain := "domain-a"
	now := time.Unix(1800000000, 0)
	txn := NewRegistrationTxn()
	txn.Username = "proof_creator"
	txn.DisplayName = "Proof Creator"
	txn.EmailAddress = "proof@example.invalid"
	txn.Password = "synthetic-password"
	txn.Secret = "synthetic-invite-code"
	txn.OutboxTemplate = "qwerty-outbox"
	txn.Next = "/oauth/authorize?client_id=app&state=abc"
	token, err := txn.SealConfirmation(key, domain, now)
	require.NoError(t, err)
	second, err := txn.SealConfirmation(key, domain, now)
	require.NoError(t, err)
	require.NotEqual(t, token, second, "random nonce must vary")
	require.True(t, strings.HasPrefix(token, registrationConfirmationPrefix))
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, registrationConfirmationPrefix))
	require.NoError(t, err)
	require.NotContains(t, string(decoded), txn.Password)
	require.NotContains(t, string(decoded), txn.Secret)
	require.NotContains(t, string(decoded), txn.EmailAddress)
	require.NotContains(t, string(decoded), "oauth/authorize")
	got, err := OpenRegistrationConfirmation(token, key, domain, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, txn, got)
	decoded[len(decoded)-1] ^= 1
	tampered := registrationConfirmationPrefix + base64.RawURLEncoding.EncodeToString(decoded)
	for _, tc := range []struct {
		name, token, key, domain string
		at time.Time
	}{
		{"tamper", tampered, key, domain, now},
		{"cross-domain", token, key, "domain-b", now},
		{"wrong-key", token, strings.Repeat("cd", 32), domain, now},
		{"invalid-key", token, "bad", domain, now},
		{"expired", token, key, domain, now.Add(24*time.Hour)},
		{"future", token, key, domain, now.Add(-time.Second)},
		{"legacy", "eyJhbGciOiJIUzUxMiJ9.e30.signature", key, domain, now},
		{"truncated", "rc1.AA", key, domain, now},
		{"oversize", "rc1."+strings.Repeat("a", maxRegistrationConfirmationSize), key, domain, now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := OpenRegistrationConfirmation(tc.token, tc.key, tc.domain, tc.at)
			require.Error(t, err)
			require.Equal(t, errRegistrationConfirmation, err)
		})
	}
	_, err = txn.SealConfirmation("invalid", domain, now)
	require.Error(t, err)
}
