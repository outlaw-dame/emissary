package mediaproxy

import (
	"sync"
	"time"
)

// hostLimiter keeps one remote server from being hit harder than it should be, and keeps one
// remote server from using every connection this one has.  Each host gets a number of requests
// in flight at once and a number of new requests per window.  A request over either limit is
// refused at once, not queued, so a slow host cannot pile up waiting requests here.
type hostLimiter struct {
	mutex       sync.Mutex
	hosts       map[string]*hostState
	maxInFlight int
	perWindow   int
	window      time.Duration
	maxHosts    int
}

type hostState struct {
	inFlight    int
	windowStart time.Time
	count       int
}

func newHostLimiter(maxInFlight int, perWindow int, window time.Duration, maxHosts int) *hostLimiter {
	return &hostLimiter{hosts: map[string]*hostState{}, maxInFlight: maxInFlight, perWindow: perWindow, window: window, maxHosts: maxHosts}
}

// acquire reserves one request to a host.  When it returns true the caller must call release.
func (limiter *hostLimiter) acquire(host string, now time.Time) bool {

	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()

	state, ok := limiter.hosts[host]

	if !ok {

		// RULE: the table is bounded, because the hosts come from remote documents.  Idle hosts are
		// forgotten first; if every one is busy, a new host has to wait.
		if len(limiter.hosts) >= limiter.maxHosts {
			limiter.forgetIdle(now)

			if len(limiter.hosts) >= limiter.maxHosts {
				return false
			}
		}

		state = &hostState{windowStart: now}
		limiter.hosts[host] = state
	}

	if now.Sub(state.windowStart) >= limiter.window {
		state.windowStart = now
		state.count = 0
	}

	if state.inFlight >= limiter.maxInFlight || state.count >= limiter.perWindow {
		return false
	}

	state.inFlight++
	state.count++
	return true
}

// release gives back what acquire reserved.
func (limiter *hostLimiter) release(host string) {

	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()

	if state, ok := limiter.hosts[host]; ok && state.inFlight > 0 {
		state.inFlight--
	}
}

// forgetIdle drops every host with nothing in flight whose window has ended.  The caller holds the lock.
func (limiter *hostLimiter) forgetIdle(now time.Time) {

	for host, state := range limiter.hosts {
		if state.inFlight == 0 && now.Sub(state.windowStart) >= limiter.window {
			delete(limiter.hosts, host)
		}
	}
}
