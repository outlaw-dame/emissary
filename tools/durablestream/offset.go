package durablestream

import (
	"fmt"
	"strconv"
)

// offsetWidth is the number of digits in every offset this package mints. Zero-padding makes
// a lexicographic comparison of two offsets agree with a numeric one, which the protocol
// requires (section 8, "Lexicographically Sortable"). 20 digits hold any uint64.
const offsetWidth = 20

// OffsetStart is the protocol's sentinel for "the beginning of the stream".
const OffsetStart = "-1"

// OffsetNow is the protocol's sentinel for "the current tail; skip everything already there".
const OffsetNow = "now"

// FormatOffset returns the offset that sits just after message number `sequence`.
// FormatOffset(0) is the position before the first message.
func FormatOffset(sequence uint64) string {
	return fmt.Sprintf("%0*d", offsetWidth, sequence)
}

// requestedOffset is a parsed "offset" query parameter
type requestedOffset struct {
	after uint64 // read messages whose sequence is greater than this
	now   bool   // TRUE for the "now" sentinel: start at the tail, whatever it is
}

// parseOffset reads an "offset" query parameter. An empty value and "-1" both mean the start of
// the stream. Anything else must be an offset this package minted: exactly offsetWidth digits.
func parseOffset(value string) (requestedOffset, error) {

	switch value {

	case "", OffsetStart:
		return requestedOffset{}, nil

	case OffsetNow:
		return requestedOffset{now: true}, nil
	}

	// RULE: Accept only the exact shape FormatOffset produces, so every offset has one spelling
	if len(value) != offsetWidth {
		return requestedOffset{}, fmt.Errorf("offset must be %d digits", offsetWidth)
	}

	for _, character := range value {
		if character < '0' || character > '9' {
			return requestedOffset{}, fmt.Errorf("offset must be %d digits", offsetWidth)
		}
	}

	after, err := strconv.ParseUint(value, 10, 64)

	if err != nil {
		return requestedOffset{}, fmt.Errorf("offset is out of range: %w", err)
	}

	return requestedOffset{after: after}, nil
}
