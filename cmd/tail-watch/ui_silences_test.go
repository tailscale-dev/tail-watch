package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// runSilenceJS evaluates the silence block of app.js followed by tail under
// bun or node and returns what tail printed. It skips when neither runtime
// is installed. TZ=UTC makes the local clock in silenceNote fixed.
func runSilenceJS(t *testing.T, tail string) []byte {
	t.Helper()
	runtime, err := exec.LookPath("bun")
	if err != nil {
		runtime, err = exec.LookPath("node")
		if err != nil {
			t.Skip("neither bun nor node is installed")
		}
	}
	src, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "// --- silence: pure, no DOM; ui_silences_test.go runs this block ---")
	end := strings.Index(text, "// --- end silence ---")
	if start < 0 || end < start {
		t.Fatal("silence block not found in app.js")
	}
	cmd := exec.CommandContext(t.Context(), runtime, "-e", text[start:end]+"\n"+tail+"\n")
	cmd.Env = silenceJSEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

func silenceJSEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TZ=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TZ=UTC")
}

type silenceJSCase struct {
	Fn       string         `json:"fn"`
	Silence  map[string]any `json:"silence,omitempty"`
	Now      string         `json:"now,omitempty"`
	Target   string         `json:"target,omitempty"`
	Duration string         `json:"duration,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	want     any
}

func silenceCase(
	fn string, silence map[string]any, now, target, duration, reason string, want any,
) silenceJSCase {
	return silenceJSCase{
		Fn: fn, Silence: silence, Now: now, Target: target, Duration: duration, Reason: reason, want: want,
	}
}

func TestUISilenceHelpers(t *testing.T) {
	t.Parallel()
	same := map[string]any{
		"ends_at": "2026-04-02T14:30:00Z", "created_by": "alice@example.com", "reason": "kernel upgrade",
	}
	tests := []silenceJSCase{
		silenceCase(
			"note", same, "2026-04-02T12:00:00Z", "", "", "",
			"Silenced until 14:30 by alice@example.com: kernel upgrade",
		),
		silenceCase(
			"note",
			map[string]any{
				"ends_at": "2026-04-03T01:05:00Z", "created_by": "alice@example.com", "reason": "kernel upgrade",
			},
			"2026-04-02T22:00:00Z", "", "", "",
			"Silenced until 2026-04-03 01:05 by alice@example.com: kernel upgrade",
		),
		silenceCase(
			"note",
			map[string]any{"ends_at": "2026-04-02T14:30:00Z", "created_by": "", "reason": "kernel upgrade"},
			"2026-04-02T12:00:00Z", "", "", "",
			"Silenced until 14:30 by unknown: kernel upgrade",
		),
		silenceCase(
			"note",
			map[string]any{"ends_at": "2026-04-02T14:30:00Z", "reason": "kernel upgrade"},
			"2026-04-02T12:00:00Z", "", "", "",
			"Silenced until 14:30 by unknown: kernel upgrade",
		),
		silenceCase(
			"payload", nil, "", "nyc-router", "2h", "kernel upgrade",
			map[string]any{"target": "nyc-router", "reason": "kernel upgrade", "duration": "2h"},
		),
	}
	input, err := json.Marshal(tests)
	if err != nil {
		t.Fatal(err)
	}
	script := `const cases = ` + string(input) + `;
console.log(JSON.stringify(cases.map((c) => {
  switch (c.fn) {
    case "note": return silenceNote(c.silence, c.now);
    case "payload": return silencePayload(c.target, c.duration, c.reason);
    default: return null;
  }
})));`
	out := runSilenceJS(t, script)
	var got []any
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	if len(got) != len(tests) {
		t.Fatalf("got %d results, want %d", len(got), len(tests))
	}
	for i, tc := range tests {
		if !reflect.DeepEqual(got[i], tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.Fn, got[i], tc.want)
		}
	}
}
