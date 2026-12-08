package service

import (
	"sync"
	"time"

	"github.com/benpate/exp"
)

const (
	// groupCheckLifetime is how long what Changed learned about a group thread is trusted before the thread is
	// read from the top again.  It bounds how stale a deleted message can leave the answer.
	groupCheckLifetime = 2 * time.Minute

	// groupCheckLimit is the most group threads remembered at once
	groupCheckLimit = 2048
)

// groupCheck is what the last Changed call learned about one group thread: the date of its newest received
// and newest sent message, and how far up the User's messages that call read.  A group's messages cannot be
// narrowed in the database (any member may send), so finding its newest message can mean reading far back
// through other people's mail.  With this, the next call only reads what arrived since.
type groupCheck struct {
	received     int64
	sent         int64
	receivedSeen int64 // the newest direct message the last read saw, whoever it was from
	sentSeen     int64 // the newest sent message the last read saw
	at           time.Time
}

// groupChecks remembers groupCheck values, per User and thread.  It is kept in memory and used by one server
// only; losing it, or it going stale, costs a full read and nothing else.
type groupChecks struct {
	mutex   sync.Mutex
	entries map[string]groupCheck
}

func newGroupChecks() *groupChecks {
	return &groupChecks{entries: map[string]groupCheck{}}
}

// get returns the entry for a User's thread, if there is one that has not expired
func (checks *groupChecks) get(name string, now time.Time) (groupCheck, bool) {

	if checks == nil {
		return groupCheck{}, false
	}

	checks.mutex.Lock()
	defer checks.mutex.Unlock()

	entry, found := checks.entries[name]

	if !found || now.Sub(entry.at) >= groupCheckLifetime {
		delete(checks.entries, name)
		return groupCheck{}, false
	}

	return entry, true
}

// set remembers an entry, making room first if the table is full
func (checks *groupChecks) set(name string, entry groupCheck) {

	if checks == nil {
		return
	}

	checks.mutex.Lock()
	defer checks.mutex.Unlock()

	if _, found := checks.entries[name]; !found && len(checks.entries) >= groupCheckLimit {

		for key, old := range checks.entries {
			if entry.at.Sub(old.at) >= groupCheckLifetime {
				delete(checks.entries, key)
			}
		}

		// Everything is still fresh: forget it all, which only costs each thread one full read
		if len(checks.entries) >= groupCheckLimit {
			clear(checks.entries)
		}
	}

	checks.entries[name] = entry
}

// newestMatch reads a newest-first scan until `keep` accepts a row, and returns that row's date (zero if
// none did) and the date of the very first row (zero if there were no rows)
func newestMatch[T any](scan func(visit func([]T) bool) error, keep func(T) bool, dateOf func(T) int64) (match int64, top int64, err error) {

	err = scan(func(page []T) bool {

		if top == 0 {
			top = dateOf(page[0])
		}

		for _, row := range page {
			if keep(row) {
				match = dateOf(row)
				return false
			}
		}

		return true
	})

	return match, top, err
}

// since narrows criteria to rows as new as `date`, when there is one
func since(criteria exp.Expression, date int64) exp.Expression {

	if date <= 0 {
		return criteria
	}

	return criteria.And(exp.GreaterOrEqual("createDate", date))
}
