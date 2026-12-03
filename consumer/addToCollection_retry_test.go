package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// A reply whose parent has not joined its context yet is retried after 1, 10, and 60 minutes, each
// retry carrying its counter and signed apart from the task before it, and then given up on
func TestNextContextRetry_BoundedRetries(t *testing.T) {

	args := mapof.Any{
		"hostname": "local.example",
		"userId":   "000000000000000000000001",
		"actorId":  "https://remote.example/users/alice",
		"url":      "https://remote.example/notes/2",
	}

	signatures := map[string]bool{"AddToCollection:local.example:https://remote.example/notes/2": true}
	delays := make([]int, 0)

	for range 3 {

		next, delay, retry := nextContextRetry(service.ContextParentPending, args)
		require.True(t, retry)

		require.Equal(t, args.GetString("hostname"), next.GetString("hostname"))
		require.Equal(t, args.GetString("userId"), next.GetString("userId"))
		require.Equal(t, args.GetString("actorId"), next.GetString("actorId"))
		require.Equal(t, args.GetString("url"), next.GetString("url"))
		require.Equal(t, args.GetInt("contextRetry")+1, next.GetInt("contextRetry"))

		signature := contextRetrySignature(next)
		require.False(t, signatures[signature], "a retry never dedupes against an earlier task")
		signatures[signature] = true

		delays = append(delays, delay)
		args = next
	}

	require.Equal(t, []int{1, 10, 60}, delays)

	// The fourth time, it gives up
	_, _, retry := nextContextRetry(service.ContextParentPending, args)
	require.False(t, retry)

	// A counter that was tampered with past the end, or below zero, never extends the chain
	_, _, retry = nextContextRetry(service.ContextParentPending, mapof.Any{"url": "x", "contextRetry": 99})
	require.False(t, retry)

	next, delay, retry := nextContextRetry(service.ContextParentPending, mapof.Any{"url": "x", "contextRetry": -4})
	require.True(t, retry)
	require.Equal(t, 1, next.GetInt("contextRetry"))
	require.Equal(t, 1, delay)
}

// A refusal is final: an unrelated claim, a closed thread, or a blocked sender is never retried,
// and neither is an item that was admitted
func TestNextContextRetry_RefusalIsNotRetried(t *testing.T) {

	args := mapof.Any{"hostname": "local.example", "url": "https://evil.example/notes/spam"}

	_, _, retry := nextContextRetry(service.ContextRefused, args)
	require.False(t, retry)

	_, _, retry = nextContextRetry(service.ContextAdmitted, args)
	require.False(t, retry)
}
