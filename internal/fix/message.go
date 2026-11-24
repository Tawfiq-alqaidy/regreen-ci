package fix

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// Delimit wraps untrusted text (a CI log, a check's output) in start and end
// markers that carry the same random id:
//
//	<<<UNTRUSTED_<LABEL> id=<16 hex digits>>>>
//	<text>
//	<<<END_UNTRUSTED_<LABEL> id=<same>>>>
//
// The id is fresh for every block and comes from crypto/rand, so text that
// contains an end marker cannot close the block early: it would have to guess
// the id.
func Delimit(label, text string) string {
	label = strings.ToUpper(label)
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails; see crypto/rand.Read
	id := hex.EncodeToString(b[:])
	return "<<<UNTRUSTED_" + label + " id=" + id + ">>>\n" + text + "\n<<<END_UNTRUSTED_" + label + " id=" + id + ">>>"
}
