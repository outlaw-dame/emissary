package handler

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A key may be counted up to the limit, and is then refused with a wait that shrinks as time passes
func TestWindowCounter_RefusesPastTheLimit(t *testing.T) {

	clock := newFakeClock()
	counter := newWindowCounter(2, time.Minute, 100, clock.Now)

	for range 2 {
		ok, _ := counter.take("a")
		require.True(t, ok)
	}

	ok, wait := counter.take("a")
	require.False(t, ok)
	require.Equal(t, time.Minute, wait)

	clock.Advance(20 * time.Second)
	ok, wait = counter.take("a")
	require.False(t, ok)
	require.Equal(t, 40*time.Second, wait)

	// Refusals are not counted, so the window still ends when it was going to
	clock.Advance(40 * time.Second)
	ok, _ = counter.take("a")
	require.True(t, ok)

	// Other keys have their own count
	ok, _ = counter.take("b")
	require.True(t, ok)
}

// Tracking is bounded: a flood of new keys drops the oldest, and ended windows are cleared away
func TestWindowCounter_StaysBounded(t *testing.T) {

	clock := newFakeClock()
	counter := newWindowCounter(1, time.Minute, 50, clock.Now)

	for index := range 500 {
		counter.take("key" + strconv.Itoa(index))
		require.LessOrEqual(t, counter.size(), 50)
	}

	require.Equal(t, 50, counter.size())
	require.Len(t, counter.entries, 50, "the lookup map must shrink with the list")

	// The newest keys are still counted, the oldest were dropped
	ok, _ := counter.take("key499")
	require.False(t, ok)
	ok, _ = counter.take("key0")
	require.True(t, ok)

	// Everything is forgotten once its window has ended
	clock.Advance(2 * time.Minute)
	counter.take("fresh")
	require.Equal(t, 1, counter.size())
	require.Len(t, counter.entries, 1)
}

// The client is counted first, so a client that is over its limit cannot use up an address's allowance
func TestGuestCodeLimits_ClientIsCheckedBeforeAddress(t *testing.T) {

	clock := newFakeClock()
	limits := newGuestCodeLimits(clock.Now)

	for range guestCodesPerClient {
		ok, _ := limits.allow("host", "1.1.1.1", "x@example.test")
		_ = ok
	}

	// x@example.test used up its three already; use a victim the abuser never reached
	for range 10 {
		ok, _ := limits.allow("host", "1.1.1.1", "victim@example.test")
		require.False(t, ok)
	}

	ok, _ := limits.allow("host", "2.2.2.2", "victim@example.test")
	require.True(t, ok, "the victim's own allowance must be untouched")

	// Another domain on the same server has its own counts
	ok, _ = limits.allow("other-host", "1.1.1.1", "victim@example.test")
	require.True(t, ok, "counts are per domain, so the same client starts fresh on another one")
}

func TestNormalizeIdentifier(t *testing.T) {

	for input, expected := range map[string]string{
		"Reader@Example.test":                "reader@example.test",
		" reader@example.test ":              "reader@example.test",
		"Jane Reader <Reader@Example.test>":  "reader@example.test",
		"@Someone@Example.TEST":              "@someone@example.test",
		"https://Example.test/Users/Someone": "https://example.test/users/someone",
	} {
		require.Equal(t, expected, normalizeIdentifier(input), input)
	}
}

// Every address in one IPv6 /64 is one client, so rotating inside a prefix does not dodge the limit, while a
// different prefix, and the IPv4 form of an address, stay separate
func TestGuestCodeLimits_IPv6ClientsShareTheirPrefix(t *testing.T) {

	clock := &fakeClock{}
	limits := newGuestCodeLimits(clock.Now)

	for index := range guestCodesPerClient {
		address := fmt.Sprintf("2001:db8:1:2:%x::1", index+1)
		ok, _ := limits.allow("host", address, fmt.Sprintf("user%d@example.test", index))
		require.True(t, ok, address)
	}

	ok, _ := limits.allow("host", "2001:db8:1:2:ffff::9", "another@example.test")
	require.False(t, ok, "a new address in the same /64 is the same client")

	ok, _ = limits.allow("host", "2001:db8:1:3::1", "another@example.test")
	require.True(t, ok, "the next /64 is a different client")

	require.Equal(t, "2001:db8:1:2::/64", clientKey("2001:db8:1:2:aaaa:bbbb:cccc:dddd"))
	require.Equal(t, "192.0.2.7", clientKey("::ffff:192.0.2.7"))
	require.Equal(t, "192.0.2.7", clientKey("192.0.2.7"))
	require.Equal(t, "not an ip", clientKey("not an ip"))
}
