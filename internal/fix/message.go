package fix

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/failure"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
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

// Limits for the summary the agent passes to submit_fix.
const (
	maxSummaryLines   = 50
	maxSummaryBytes   = 2000
	maxSubjectBytes   = 72
	subjectPrefix     = "fix(regreen): "
	trailerQuoteMark  = "> "
	trailerLinePrefix = "regreen-"
)

// sanitizeSummary cleans the agent's summary for a commit message: it is
// trimmed and capped with failure.TrimLog (50 lines, 2000 bytes), and every
// line that starts, after spaces, with "Regreen-" (in any case) is quoted
// with "> ", so the summary cannot add a trailer of regreen's own. The result
// has no leading or trailing blank space.
func sanitizeSummary(summary string) string {
	text, _ := failure.TrimLog(summary, failure.Limits{MaxLines: maxSummaryLines, MaxBytes: maxSummaryBytes})
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.ToLower(strings.TrimLeft(l, " \t")), trailerLinePrefix) {
			lines[i] = trailerQuoteMark + l
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// BuildMessage returns the commit message of fix attempt number attempt for
// failureID:
//
//	fix(regreen): <first line of the summary, at most 72 bytes>
//
//	<remaining lines, if any>
//
//	Regreen-Fix: <failure id>
//	Regreen-Attempt: <attempt>
//
// The summary goes through sanitizeSummary. The trailers always form the
// last paragraph, which is the only one git reads trailers from.
func BuildMessage(summary, failureID string, attempt int) string {
	first, rest, _ := strings.Cut(sanitizeSummary(summary), "\n")
	var b strings.Builder
	b.WriteString(subjectPrefix)
	b.WriteString(cutAtRune(strings.TrimSpace(first), maxSubjectBytes))
	b.WriteString("\n\n")
	if rest = strings.Trim(rest, "\n"); strings.TrimSpace(rest) != "" {
		b.WriteString(rest)
		b.WriteString("\n\n")
	}
	b.WriteString(vcs.TrailerFix + ": " + failureID + "\n")
	b.WriteString(vcs.TrailerAttempt + ": " + strconv.Itoa(attempt) + "\n")
	return b.String()
}

// autofixMessage is the message of the commit that holds a fix command's
// changes. It has no Regreen-Attempt trailer: an autofix is not an attempt.
func autofixMessage(check, failureID string) string {
	return "regreen: autofix " + check + "\n\n" +
		vcs.TrailerFix + ": " + failureID + "\n" +
		vcs.TrailerAutofix + ": " + check + "\n"
}

// cutAtRune returns at most n bytes of s, cut at a rune boundary.
func cutAtRune(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// checkTrailerValue makes sure a failure ID can be written as a trailer
// value that git reads back unchanged: a space or control character could
// end the value early, fold it, or start another trailer.
func checkTrailerValue(id string) error {
	if !utf8.ValidString(id) {
		return errors.New("failure_id is not valid UTF-8")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("failure_id contains a space or control character")
		}
	}
	return nil
}
