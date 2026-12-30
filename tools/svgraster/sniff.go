package svgraster

import "bytes"

// Sniff reports whether a file's leading bytes open an SVG document: an optional byte-order mark,
// XML declaration, comments and a simple DOCTYPE, followed by an <svg> root element.  It looks at
// the header only, so it is a routing decision and never a safety decision: Rasterize validates
// the whole document before anything is drawn.
func Sniff(header []byte) bool {

	header = bytes.TrimPrefix(header, []byte("\xEF\xBB\xBF"))

	for {
		header = bytes.TrimLeft(header, " \t\r\n")

		switch {

		case bytes.HasPrefix(header, []byte("<?xml")):
			header = skipPast(header, []byte("?>"))

		case bytes.HasPrefix(header, []byte("<!--")):
			header = skipPast(header, []byte("-->"))

		case hasPrefixFold(header, "<!doctype"):
			header = skipPast(header, []byte(">"))

		case hasPrefixFold(header, "<svg"):
			rest := header[4:]

			if len(rest) == 0 {
				return true
			}

			switch rest[0] {
			case ' ', '\t', '\r', '\n', '>', '/':
				return true
			}

			return false

		default:
			return false
		}

		if header == nil {
			return false
		}
	}
}

// skipPast returns what follows the first marker in a slice, or nil when the marker is not there.
func skipPast(data []byte, marker []byte) []byte {

	index := bytes.Index(data, marker)

	if index < 0 {
		return nil
	}

	return data[index+len(marker):]
}

// hasPrefixFold is a case-insensitive bytes.HasPrefix for an ASCII prefix.
func hasPrefixFold(data []byte, prefix string) bool {

	if len(data) < len(prefix) {
		return false
	}

	return bytes.EqualFold(data[:len(prefix)], []byte(prefix))
}
