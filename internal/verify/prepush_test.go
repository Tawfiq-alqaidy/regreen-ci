package verify

import (
	"strings"
	"testing"
)

func TestParsePrePush(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	zero := strings.Repeat("0", 40)
	long := strings.Repeat("c", 64)
	in := "refs/heads/fix " + a + " refs/heads/fix " + b + "\n" +
		"(delete) " + zero + " refs/heads/old " + a + "\n" +
		"refs/heads/new " + long + " refs/heads/new " + strings.Repeat("0", 64) + "\n"
	got, err := ParsePrePush(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []PushedRef{
		{LocalRef: "refs/heads/fix", LocalSHA: a, RemoteRef: "refs/heads/fix", RemoteSHA: b},
		{LocalRef: "(delete)", LocalSHA: zero, RemoteRef: "refs/heads/old", RemoteSHA: a},
		{LocalRef: "refs/heads/new", LocalSHA: long, RemoteRef: "refs/heads/new", RemoteSHA: strings.Repeat("0", 64)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if got[0].Deletes() || !got[1].Deletes() || got[2].Deletes() {
		t.Errorf("Deletes = %v %v %v", got[0].Deletes(), got[1].Deletes(), got[2].Deletes())
	}

	if got, err := ParsePrePush(strings.NewReader("")); err != nil || len(got) != 0 {
		t.Errorf("empty input = %+v, %v", got, err)
	}
	// The last line may lack its newline.
	if got, err := ParsePrePush(strings.NewReader("r " + a + " r " + b)); err != nil || len(got) != 1 {
		t.Errorf("no final newline = %+v, %v", got, err)
	}
}

func TestParsePrePushIsStrict(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	ok := "refs/heads/x " + a + " refs/heads/x " + b
	bad := map[string]string{
		"three fields":      "refs/heads/x " + a + " refs/heads/x",
		"five fields":       ok + " extra",
		"double space":      "refs/heads/x  " + a + " refs/heads/x " + b,
		"tab separator":     "refs/heads/x\t" + a + " refs/heads/x " + b,
		"carriage return":   ok + "\r",
		"short sha":         "refs/heads/x " + a[:39] + " refs/heads/x " + b,
		"upper-case sha":    "refs/heads/x " + strings.ToUpper(a) + " refs/heads/x " + b,
		"mixed sha lengths": "refs/heads/x " + a + " refs/heads/x " + strings.Repeat("b", 64),
		"non-hex sha":       "refs/heads/x " + strings.Repeat("g", 40) + " refs/heads/x " + b,
		"empty line":        ok + "\n\n" + ok,
		"control in ref":    "refs/heads/\x1bx " + a + " refs/heads/x " + b,
		"unicode space":     "refs/heads/\u00a0x " + a + " refs/heads/x " + b,
		"bidi override":     "refs/heads/\u202ex " + a + " refs/heads/x " + b,
		"zero-width space":  "refs/heads/x " + a + " refs/heads/\u200bx " + b,
		"leading space":     " " + ok,
		"trailing space":    ok + " ",
	}
	for name, in := range bad {
		if got, err := ParsePrePush(strings.NewReader(in + "\n")); err == nil {
			t.Errorf("%s: parsed as %+v", name, got)
		}
	}
	if _, err := ParsePrePush(strings.NewReader(strings.Repeat(ok+"\n", 1000))); err != nil {
		t.Errorf("1000 lines: %v", err)
	}
	if _, err := ParsePrePush(strings.NewReader(strings.Repeat(ok+"\n", 1001))); err == nil {
		t.Error("1001 lines parsed")
	}
	if _, err := ParsePrePush(strings.NewReader("refs/heads/" + strings.Repeat("x", 1<<20) + " " + a + " r " + b + "\n")); err == nil {
		t.Error("a 1 MiB ref parsed")
	}
}
