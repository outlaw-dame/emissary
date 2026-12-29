package handler

import (
	"container/list"
	"net/mail"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/labstack/echo/v4"
)

// Sending a guest code mails (or messages) someone who never asked for it, so the routes that do it are the
// obvious way to flood an inbox.  These limits cap how often one address, and one client, can trigger a send.
//
//   - They are kept in memory, per process.  With several servers behind one balancer a determined sender gets
//     up to that many times the limit.  That is accepted: the limit exists to stop a loop or a casual abuser,
//     and a shared counter would add a database write to every sign-in request.  The codes themselves are still
//     single use, which the database enforces.
//   - A counter only tracks a bounded number of keys.  The oldest are dropped first, so an attacker who invents
//     addresses cannot grow memory, and the client limit is checked first so one client cannot invent enough of
//     them to push a real person's counter out.
//   - Known trade-off: anyone who can name an address can use up its allowance and keep the owner from
//     getting a code for up to one window.  That is the price of stopping inbox flooding without accounts,
//     and the owner can still use a code already in their inbox.
//   - Known gap: a fediverse handle is looked up on the remote server before the send, so a handle that
//     resolves answers a little slower than one that does not.  The page itself is identical either way.

const (
	// guestCodeWindow is how long a counter runs before it starts over
	guestCodeWindow = 15 * time.Minute

	// guestCodesPerAddress is how many codes one address may be sent in a window
	guestCodesPerAddress = 3

	// guestCodesPerClient is how many codes one client may ask for in a window, across all addresses
	guestCodesPerClient = 15

	// guestCodeMaxKeys is how many addresses (and, separately, clients) each counter tracks at once
	guestCodeMaxKeys = 10000

	// guestCodeMaxIdentifier is the longest identifier worth looking at.  Email addresses stop at 254 characters.
	guestCodeMaxIdentifier = 512
)

// windowCounter counts events per key in fixed windows, and remembers a bounded number of keys
type windowCounter struct {
	mutex   sync.Mutex
	limit   int
	window  time.Duration
	maxKeys int
	now     func() time.Time
	entries map[string]*list.Element
	order   *list.List // oldest window start first
}

type windowEntry struct {
	key   string
	start time.Time
	count int
}

func newWindowCounter(limit int, window time.Duration, maxKeys int, now func() time.Time) *windowCounter {
	return &windowCounter{
		limit:   limit,
		window:  window,
		maxKeys: maxKeys,
		now:     now,
		entries: make(map[string]*list.Element),
		order:   list.New(),
	}
}

// take counts one event for the key.  It returns TRUE when the event is within the limit, or FALSE and how long
// to wait when it is not.  A refused event is not counted, so waiting out the window always works.
func (counter *windowCounter) take(key string) (bool, time.Duration) {

	counter.mutex.Lock()
	defer counter.mutex.Unlock()

	now := counter.now()

	// Windows that have ended sit at the front of the list
	for front := counter.order.Front(); front != nil; front = counter.order.Front() {
		entry := front.Value.(*windowEntry)
		if now.Sub(entry.start) < counter.window {
			break
		}
		counter.remove(front)
	}

	if element, found := counter.entries[key]; found {

		entry := element.Value.(*windowEntry)

		if entry.count >= counter.limit {
			return false, entry.start.Add(counter.window).Sub(now)
		}

		entry.count++
		return true, 0
	}

	// Make room for a new key by dropping the oldest
	for counter.order.Len() >= counter.maxKeys {
		counter.remove(counter.order.Front())
	}

	counter.entries[key] = counter.order.PushBack(&windowEntry{key: key, start: now, count: 1})
	return true, 0
}

func (counter *windowCounter) remove(element *list.Element) {
	delete(counter.entries, element.Value.(*windowEntry).key)
	counter.order.Remove(element)
}

// size returns how many keys are tracked right now
func (counter *windowCounter) size() int {
	counter.mutex.Lock()
	defer counter.mutex.Unlock()
	return counter.order.Len()
}

// guestCodeLimits holds the two counters that guard every route that sends a guest code
type guestCodeLimits struct {
	addresses *windowCounter
	clients   *windowCounter
}

func newGuestCodeLimits(now func() time.Time) *guestCodeLimits {
	return &guestCodeLimits{
		addresses: newWindowCounter(guestCodesPerAddress, guestCodeWindow, guestCodeMaxKeys, now),
		clients:   newWindowCounter(guestCodesPerClient, guestCodeWindow, guestCodeMaxKeys, now),
	}
}

// guestCodeLimiter is the process-wide limiter.  Tests swap it for one with their own clock.
var guestCodeLimiter = newGuestCodeLimits(time.Now)

// allow counts one guest code for this client and address, and says whether it may be sent.  The client is
// counted first and the address only when the client passes, so a client over its limit cannot also run up
// the counters of addresses it does not own.
func (limits *guestCodeLimits) allow(hostname string, clientIP string, identifier string) (bool, time.Duration) {

	if ok, wait := limits.clients.take(hostname + "|" + clientKey(clientIP)); !ok {
		return false, wait
	}

	return limits.addresses.take(hostname + "|" + normalizeIdentifier(identifier))
}

// clientKey is what the client counter tracks.  An IPv6 customer is normally handed a whole /64, so
// counting single addresses would let one machine pick a fresh client every request.  IPv6 addresses
// are reduced to their /64 prefix (an IPv4-mapped one counts as the IPv4 address it wraps).
func clientKey(clientIP string) string {

	address, err := netip.ParseAddr(strings.TrimSpace(clientIP))

	if err != nil {
		return clientIP
	}

	address = address.Unmap().WithZone("")

	if address.Is4() {
		return address.String()
	}

	prefix, err := address.Prefix(64)

	if err != nil {
		return clientIP
	}

	return prefix.String()
}

// normalizeIdentifier reduces an identifier to the form that counts as the same one: an email address is
// compared without case or its display name, and anything else without case or surrounding space
func normalizeIdentifier(identifier string) string {

	identifier = strings.TrimSpace(identifier)

	if parsed, err := mail.ParseAddress(identifier); err == nil {
		identifier = parsed.Address
	}

	return strings.ToLower(identifier)
}

// allowGuestCode asks the process-wide limiter whether a code may be sent to this identifier for this request.
// It returns TRUE if so.  Otherwise it has already set Retry-After, and returns the wait.
func allowGuestCode(ctx echo.Context, factory *service.Factory, identifier string) (bool, time.Duration) {

	ok, wait := guestCodeLimiter.allow(factory.Hostname(), factory.ClientIP(ctx.Request()), identifier)

	if ok {
		return true, 0
	}

	// Round up, so a client that waits exactly this long is not refused again
	seconds := int((wait + time.Second - 1) / time.Second)
	ctx.Response().Header().Set("Retry-After", strconv.Itoa(max(seconds, 1)))
	return false, wait
}
