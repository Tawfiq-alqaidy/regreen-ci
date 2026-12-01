package verify

import (
	"io"
	"strconv"
	"strings"
)

// shortLen is how many hex digits of a commit name the reports print.
const shortLen = 12

// Text writes the verdict for humans: one verdict line, then, for each
// failing fix commit, its short hash and one line per reason as
// "rule: file:line: message". File names, messages and the branch name come
// from commits or the remote, so each is quoted. A write error is not
// reported: the verdict is in the exit status, the report only explains it.
func Text(w io.Writer, r Result) {
	var out strings.Builder
	verdict := "FAIL"
	if r.OK {
		verdict = "PASS"
	}
	line := "regreen verify: " + verdict + ": " + r.Message
	if r.BaseBranch != "" {
		line += " (base branch " + strconv.Quote(r.BaseBranch) + ")"
	}
	out.WriteString(line + "\n")
	for _, v := range r.FixCommits {
		if len(v.Reasons) == 0 {
			continue
		}
		head := "commit " + short(v.Commit)
		if v.Attempt > 0 {
			head += " (attempt " + strconv.Itoa(v.Attempt) + ")"
		}
		out.WriteString(head + ":\n")
		for _, reason := range v.Reasons {
			var b strings.Builder
			b.WriteString("  " + reason.Rule + ": ")
			if reason.File != "" {
				b.WriteString(strconv.Quote(reason.File))
				if reason.Line > 0 {
					b.WriteString(":" + strconv.Itoa(reason.Line))
				}
				b.WriteString(": ")
			}
			b.WriteString(strconv.Quote(reason.Message))
			out.WriteString(b.String() + "\n")
		}
	}
	_, _ = io.WriteString(w, out.String())
}

// GitHubAnnotations writes one GitHub Actions error annotation per reason:
//
//	::error file=<file>,line=<line>,title=regreen <rule>::<message>
//
// file and line are left out when the reason is not about one file or line.
// Every value is escaped the way GitHub documents for workflow commands, so
// text from a commit can never end the command early or start another one.
// A write error is not reported, as in Text.
func GitHubAnnotations(w io.Writer, r Result) {
	var out strings.Builder
	for _, v := range r.FixCommits {
		for _, reason := range v.Reasons {
			var props []string
			if reason.File != "" {
				props = append(props, "file="+escapeProperty(reason.File))
				if reason.Line > 0 {
					props = append(props, "line="+strconv.Itoa(reason.Line))
				}
			}
			props = append(props, "title="+escapeProperty("regreen "+reason.Rule))
			msg := "commit " + short(v.Commit) + ": " + reason.Message
			out.WriteString("::error " + strings.Join(props, ",") + "::" + escapeData(msg) + "\n")
		}
	}
	_, _ = io.WriteString(w, out.String())
}

// escapeData escapes a workflow command's message.
func escapeData(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

// escapeProperty escapes a workflow command's property value, which also
// must not hold the ':' that ends the properties or the ',' between them.
func escapeProperty(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(s)
}

// short returns the first digits of a commit name.
func short(c string) string {
	if len(c) > shortLen {
		return c[:shortLen]
	}
	return c
}
