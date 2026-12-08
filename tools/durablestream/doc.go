// Package durablestream serves the read half of the Durable Streams protocol
// (https://github.com/durable-streams/durable-streams/blob/main/PROTOCOL.md) over any ordered
// log that a caller can read by position.
//
// A stream is a URL whose JSON messages are numbered 1, 2, 3 ... in the order they were
// appended. A client reads from an offset, keeps the Stream-Next-Offset the server returns,
// and asks again from there, so a tab that slept, a phone that backgrounded the page, or a
// connection that dropped picks up exactly what it missed. Three read modes share that
// contract: catch-up (one GET), long-poll (a GET that waits for new data), and SSE (a
// text/event-stream of "data" and "control" events).
//
// Only reads are served. The protocol allows a server to implement its read path alone
// ("Independent Read/Write Implementation", section 3), and Emissary appends to its logs
// itself, so PUT, POST, and DELETE answer 405.
//
// Emissary serves three such streams, each one owner's log in MongoDB: /@me/streams/notifications
// (pointers to Notifications), /@guest/streams/access, and /@me/streams/conversations. The last two
// carry content-free entries, {"seq":n,"createDate":ms}, that only say something changed.
//
// The package is standard library only. It knows nothing about MongoDB, users, or
// authentication: the caller authorizes the request, supplies a Log to read from, and a
// Waker that says when the Log may have grown.
package durablestream
