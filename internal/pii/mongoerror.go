package pii

import (
	"regexp"
	"strings"
)

const (
	// DuplicateKeyCode is the MongoDB server error code of a duplicate key error (E11000).
	DuplicateKeyCode = 11000

	duplicateKeyMarker = "dup key:"
	duplicateKeyHead   = "E11000 duplicate key error"
	duplicateKeyIndex  = "index: "
)

// indexNamePattern accepts the names MongoDB gives to indexes (field_1_field_1, idx_x, db.coll.$name)
// and nothing else, so no text that follows the marker can pass as an index name.
var indexNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.$-]{1,127}$`)

// DuplicateKey is a MongoDB duplicate key error message (E11000) without the key values.
//
// The server always puts the values of the violated unique index in the message:
//
//	E11000 duplicate key error collection: <db>.<collection> index: phone_number_1_memory_name_1 dup key: { phone_number: "<phone>", memory_name: "<name>" }
//
// For the collections of this API those values are the CPF or the phone number of a citizen, so
// the driver text must never reach a log, a span, a job field or a response.
type DuplicateKey struct {
	// Code is DuplicateKeyCode.
	Code int
	// Index is the name of the violated unique index, empty when the message does not carry a valid one.
	Index string
	// Message is the text to log or return: the text before the server message, then
	// "duplicate key error (code 11000, index <name>)". The database, the collection and the
	// values are not in it.
	Message string
}

// ParseDuplicateKey reads a MongoDB duplicate key error text and returns it without the key
// values. ok is false when the text has no "dup key:" part, so it holds no key values.
//
// The values are not escaped in the server message (a memory name may hold quotes, braces or the
// marker itself), so nothing after the first "dup key:" is trusted: it is dropped, with whatever
// else followed the server message. The text before the server message (the wrapping of the
// driver and of the callers, e.g. "write exception: write errors: [") is kept.
func ParseDuplicateKey(text string) (DuplicateKey, bool) {
	at := strings.Index(text, duplicateKeyMarker)
	if at < 0 {
		return DuplicateKey{}, false
	}
	head := text[:at]

	indexAt := strings.LastIndex(head, duplicateKeyIndex)
	var index string
	if indexAt >= 0 {
		candidate := strings.TrimSpace(head[indexAt+len(duplicateKeyIndex):])
		if indexNamePattern.MatchString(candidate) {
			index = candidate
		}
	}

	// The prefix ends where the server message starts. Without the "E11000 duplicate key error"
	// head the format is unknown, so nothing before the marker is kept (it may hold the
	// database and the collection).
	prefix := ""
	if headAt := strings.LastIndex(head, duplicateKeyHead); headAt >= 0 {
		prefix = text[:headAt]
	}
	// The driver wraps the server message in brackets ("write exception: write errors: [E11000 ..."),
	// and the closing one went with the cut: put back the ones the prefix leaves open. Some servers
	// add their own wording before the E11000 ("Plan executor error during update :: caused by :: ").
	closing := strings.Repeat("]", max(0, strings.Count(prefix, "[")-strings.Count(prefix, "]")))

	return DuplicateKey{
		Code:    DuplicateKeyCode,
		Index:   index,
		Message: prefix + DuplicateKeyDescription(index) + closing,
	}, true
}

// RedactDuplicateKey returns text without the key values of a MongoDB duplicate key error
// message; any other text is returned unchanged. Applying it twice gives the same result.
func RedactDuplicateKey(text string) string {
	if parsed, ok := ParseDuplicateKey(text); ok {
		return parsed.Message
	}
	return text
}

// DuplicateKeyDescription is the text that stands for a duplicate key error: its code and, when
// known, the index. It is also the whole message of an error the driver reports as a duplicate key
// but whose text cannot be read (it has no "dup key:" part).
func DuplicateKeyDescription(index string) string {
	if index == "" {
		return "duplicate key error (code 11000)"
	}
	return "duplicate key error (code 11000, index " + index + ")"
}
