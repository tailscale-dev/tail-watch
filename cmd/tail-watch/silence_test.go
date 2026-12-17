package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/tstest"
)

func testClock(start time.Time) *tstest.Clock {
	return tstest.NewClock(tstest.ClockOpts{
		Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
	})
}

func newSilence(target, reason, by string, start, end time.Time) silence {
	return silence{
		Target: target, Reason: reason, CreatedBy: by, CreatedAt: start, EndsAt: end,
	}
}

func silenceAt(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, silencesFileName)
}

func readSilenceFile(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(silenceAt(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSilenceStoreSetReplaceRemove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	store := newSilenceStore(dir, testClock(start), nil)
	assertRemoveWritesNothing(t, store, dir)
	web := newSilence("web", "kernel upgrade", "ada", start, start.Add(2*time.Hour))
	assertSilenceCreated(t, store, dir, web, start)
	assertSilenceReplacedAndRemoved(t, store, dir, web, start)
}

func assertRemoveWritesNothing(t *testing.T, store *silenceStore, dir string) {
	t.Helper()
	if ok, err := store.remove("web"); ok || err != nil {
		t.Fatalf("remove missing = %v, %v", ok, err)
	}
	if _, err := os.Stat(silenceAt(t, dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove of nothing created a file: %v", err)
	}
}

func assertSilenceCreated(t *testing.T, store *silenceStore, dir string, web silence, start time.Time) {
	t.Helper()
	replaced, err := store.set(web)
	if err != nil || replaced {
		t.Fatalf("create replaced=%v err=%v", replaced, err)
	}
	info, err := os.Stat(silenceAt(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o, want 0600", info.Mode().Perm())
	}
	got, ok := store.active("web", start)
	if !ok || got.Reason != "kernel upgrade" || !got.EndsAt.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("active %+v ok=%v", got, ok)
	}
}

func assertSilenceReplacedAndRemoved(t *testing.T, store *silenceStore, dir string, web silence, start time.Time) {
	t.Helper()
	web.Reason = "still upgrading"
	web.EndsAt = start.Add(4 * time.Hour)
	replaced, err := store.set(web)
	if err != nil || !replaced {
		t.Fatalf("replace replaced=%v err=%v", replaced, err)
	}
	nas := newSilence("nas", "firmware", "ada", start, start.Add(time.Hour))
	if _, err = store.set(nas); err != nil {
		t.Fatal(err)
	}
	list := store.list(start)
	if len(list) != 2 || list[0].Target != "nas" || list[1].Target != "web" || list[1].Reason != "still upgrading" {
		t.Fatalf("list %+v", list)
	}
	if store.activeCount(start) != 2 {
		t.Fatalf("count %d", store.activeCount(start))
	}
	body := readSilenceFile(t, dir)
	if strings.Count(body, `"web"`) != 1 || !strings.Contains(body, "still upgrading") {
		t.Fatalf("file after replace: %s", body)
	}
	removed, err := store.remove("web")
	if err != nil || !removed {
		t.Fatalf("remove web = %v, %v", removed, err)
	}
	if _, ok := store.active("web", start); ok {
		t.Fatal("web still active")
	}
	if store.activeCount(start) != 1 || store.list(start)[0].Target != "nas" {
		t.Fatalf("after remove %+v", store.list(start))
	}
	if strings.Contains(readSilenceFile(t, dir), `"web"`) {
		t.Fatal("removed silence still in the file")
	}
}

func TestSilenceStoreExpiry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clk := testClock(start)
	store := newSilenceStore(dir, clk, nil)
	end := start.Add(time.Hour)
	if _, err := store.set(newSilence("web", "upgrade", "ada", start, end)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour - time.Second)
	if _, ok := store.active("web", clk.Now()); !ok {
		t.Fatal("silence ended a second early")
	}
	clk.Advance(time.Second)
	now := clk.Now()
	if !now.Equal(end) {
		t.Fatalf("clock %s, want %s", now, end)
	}
	if _, ok := store.active("web", now); ok {
		t.Fatal("silence still active at ends_at")
	}
	if got := store.list(now); got == nil || len(got) != 0 || store.activeCount(now) != 0 {
		t.Fatalf("listed after expiry: %#v", got)
	}
	if !strings.Contains(readSilenceFile(t, dir), `"web"`) {
		t.Fatal("expired silence was dropped from the file before the next write")
	}

	if _, err := store.set(newSilence("nas", "disk", "ada", now, now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	body := readSilenceFile(t, dir)
	if strings.Contains(body, `"web"`) || !strings.Contains(body, `"nas"`) {
		t.Fatalf("file after the next write: %s", body)
	}
	if _, ok := store.active("nas", now); !ok || store.activeCount(now) != 1 {
		t.Fatal("the new silence was not published")
	}
}

func TestSilenceStoreFailedWriteKeepsMap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	store := newSilenceStore(dir, testClock(start), nil)
	if _, err := store.set(newSilence("web", "upgrade", "ada", start, start.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	before := store.current.Load()
	written := readSilenceFile(t, dir)

	// A regular file cannot be a directory, so CreateTemp fails for every user.
	blocked := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.dir = blocked
	_, err := store.set(newSilence("nas", "disk", "ada", start, start.Add(time.Hour)))
	if err == nil {
		t.Fatal("write to a non-directory succeeded")
	}
	if store.current.Load() != before {
		t.Fatal("failed write published a new map")
	}
	if _, ok := store.active("web", start); !ok {
		t.Fatal("previous silence was dropped")
	}
	if _, ok := store.active("nas", start); ok {
		t.Fatal("failed write was published")
	}
	store.dir = dir
	if got := readSilenceFile(t, dir); got != written {
		t.Fatalf("file changed on a failed write:\n%s", got)
	}
}

func TestSilenceStoreNil(t *testing.T) {
	t.Parallel()
	var store *silenceStore
	now := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	if _, ok := store.active("web", now); ok {
		t.Fatal("nil store reported a silence")
	}
	if got := store.list(now); got == nil || len(got) != 0 {
		t.Fatalf("list %#v", got)
	}
	if store.activeCount(now) != 0 {
		t.Fatal("nil store counted a silence")
	}
	if _, err := store.set(newSilence("web", "x", "", now, now.Add(time.Hour))); err == nil {
		t.Fatal("nil store set succeeded")
	}
	if ok, err := store.remove("web"); ok || err != nil {
		t.Fatalf("nil remove ok=%v err=%v", ok, err)
	}
}

func TestValidateSilence(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	targets := []string{"web", "nas"}
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	tests := []struct {
		name    string
		req     silenceRequest
		wantErr []string
		wantEnd time.Time
		reason  string
	}{
		{
			name:    "two hours",
			req:     silenceRequest{Target: "web", Reason: "kernel upgrade", Duration: "2h", EndsAt: ""},
			wantErr: nil, wantEnd: now.Add(2 * time.Hour), reason: "kernel upgrade",
		},
		{
			name:    "exactly 24h",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "24h", EndsAt: ""},
			wantErr: nil, wantEnd: now.Add(maxSilence), reason: "window",
		},
		{
			name:    "exactly 24h by ends_at",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: at(maxSilence)},
			wantErr: nil, wantEnd: now.Add(maxSilence), reason: "window",
		},
		{
			name: "24h1s refused",
			req:  silenceRequest{Target: "web", Reason: "window", Duration: "24h1s", EndsAt: ""},
			wantErr: []string{
				"duration: a silence may last at most 24 hours",
			},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "25h refused",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "25h", EndsAt: ""},
			wantErr: []string{"duration: a silence may last at most 24 hours"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name: "ends_at too far",
			req:  silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: at(maxSilence + time.Second)},
			wantErr: []string{
				"ends_at: a silence may last at most 24 hours",
			},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "ends_at in the past",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: at(-time.Minute)},
			wantErr: []string{"ends_at: the silence must end in the future"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "ends_at equal to now",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: at(0)},
			wantErr: []string{"ends_at: the silence must end in the future"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name: "both fields",
			req:  silenceRequest{Target: "web", Reason: "window", Duration: "2h", EndsAt: at(2 * time.Hour)},
			wantErr: []string{
				"duration: give exactly one of duration and ends_at",
				"ends_at: give exactly one of duration and ends_at",
			},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "neither field",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: ""},
			wantErr: []string{"duration: give exactly one of duration and ends_at"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "unknown target",
			req:     silenceRequest{Target: "ghost", Reason: "window", Duration: "2h", EndsAt: ""},
			wantErr: []string{`target: no monitor named "ghost"`},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "blank reason",
			req:     silenceRequest{Target: "web", Reason: "  ", Duration: "2h", EndsAt: ""},
			wantErr: []string{"reason: reason is required"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "reason of 201 characters",
			req:     silenceRequest{Target: "web", Reason: strings.Repeat("a", 201), Duration: "2h", EndsAt: ""},
			wantErr: []string{"reason: reason must be at most 200 characters"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "reason of 200 characters",
			req:     silenceRequest{Target: "web", Reason: strings.Repeat("b", 200), Duration: "2h", EndsAt: ""},
			wantErr: nil, wantEnd: now.Add(2 * time.Hour), reason: strings.Repeat("b", 200),
		},
		{
			name:    "control character in reason",
			req:     silenceRequest{Target: "web", Reason: "line\nbreak", Duration: "2h", EndsAt: ""},
			wantErr: []string{"reason: reason must not contain control characters"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "reason is trimmed",
			req:     silenceRequest{Target: "web", Reason: "  kernel upgrade  ", Duration: "2h", EndsAt: ""},
			wantErr: nil, wantEnd: now.Add(2 * time.Hour), reason: "kernel upgrade",
		},
		{
			name:    "bad duration",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "tomorrow", EndsAt: ""},
			wantErr: []string{"duration: invalid duration"},
			wantEnd: time.Time{}, reason: "",
		},
		{
			name:    "bad ends_at",
			req:     silenceRequest{Target: "web", Reason: "window", Duration: "", EndsAt: "tomorrow"},
			wantErr: []string{"ends_at: must be RFC 3339"},
			wantEnd: time.Time{}, reason: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertValidated(t, tt.req, targets, now, tt.wantErr, tt.wantEnd, tt.reason)
		})
	}
}

func assertValidated(
	t *testing.T, req silenceRequest, targets []string, now time.Time,
	wantErr []string, wantEnd time.Time, reason string,
) {
	t.Helper()
	got, errs := validateSilence(req, targets, now)
	if len(wantErr) == 0 {
		if len(errs) != 0 || !got.EndsAt.Equal(wantEnd) || got.Reason != reason ||
			!got.CreatedAt.Equal(now) || got.CreatedBy != "" {
			t.Fatalf("got %+v errs %v", got, errs)
		}
		return
	}
	if !got.EndsAt.IsZero() || got.Target != "" {
		t.Fatalf("invalid request stored %+v", got)
	}
	if len(errs) != len(wantErr) {
		t.Fatalf("errs %v, want %v", errs, wantErr)
	}
	for i, want := range wantErr {
		if errs[i] != want && !strings.Contains(errs[i], want) {
			t.Fatalf("err %q, want %q", errs[i], want)
		}
	}
}

func TestLoadSilences(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	names := map[string]bool{"web": true, "nas": true}
	valid := newSilence("web", "kernel upgrade", "ada", now, now.Add(2*time.Hour))

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		assertLoadMissing(t, names, now)
	})

	t.Run("undecodable file", func(t *testing.T) {
		t.Parallel()
		assertLoadUndecodable(t, names, now)
	})

	t.Run("one undecodable entry", func(t *testing.T) {
		t.Parallel()
		assertUndecodableEntrySkipped(t, names, now, valid)
	})

	t.Run("valid file unchanged", func(t *testing.T) {
		t.Parallel()
		assertLoadValid(t, names, now, valid)
	})

	t.Run("expired entry", func(t *testing.T) {
		t.Parallel()
		expired := newSilence("web", "done", "ada", now.Add(-2*time.Hour), now.Add(-time.Minute))
		assertSkipped(t, names, now, expired, "expired")
	})

	t.Run("unknown target", func(t *testing.T) {
		t.Parallel()
		unknown := newSilence("ghost", "upgrade", "ada", now, now.Add(time.Hour))
		assertSkipped(t, names, now, unknown, "not a listed monitor")
	})

	t.Run("invalid stored fields", func(t *testing.T) {
		t.Parallel()
		bad := newSilence("web", strings.Repeat("a", 201), "ada", now, now.Add(time.Hour))
		assertSkipped(t, names, now, bad, "200")
		wide := newSilence("nas", "upgrade", "ada", now, now.Add(25*time.Hour))
		assertSkipped(t, names, now, wide, "24 hours")
		untrimmed := newSilence("web", "  upgrade", "ada", now, now.Add(time.Hour))
		assertSkipped(t, names, now, untrimmed, "not trimmed")
	})

	t.Run("ends more than 24 hours from now", func(t *testing.T) {
		t.Parallel()
		far := newSilence("web", "upgrade", "ada", now.Add(47*time.Hour), now.Add(48*time.Hour))
		kept := newSilence("nas", "disk replace", "ada", now, now.Add(2*time.Hour))
		assertFarSilenceSkipped(t, names, now, far, kept)
	})

	t.Run("ends exactly 24 hours from now", func(t *testing.T) {
		t.Parallel()
		edge := newSilence("web", "window", "ada", now, now.Add(maxSilence))
		assertLoadValid(t, names, now, edge)
	})
}

func assertSkipped(t *testing.T, names map[string]bool, now time.Time, entry silence, why string) {
	t.Helper()
	dir := t.TempDir()
	raw, err := json.Marshal([]silence{entry})
	if err != nil {
		t.Fatal(err)
	}
	path := silenceAt(t, dir)
	if writeErr := os.WriteFile(path, raw, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	var logs bytes.Buffer
	store := loadSilences(dir, names, testClock(now), slog.New(slog.NewJSONHandler(&logs, nil)))
	if _, ok := store.active(entry.Target, now); ok || store.activeCount(now) != 0 {
		t.Fatal("skipped entry was applied")
	}
	out := logs.String()
	if !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, entry.Target) || !strings.Contains(out, why) {
		t.Fatalf("log %s", out)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(raw, after) {
		t.Fatal("file was rewritten while loading")
	}
}

func assertFarSilenceSkipped(t *testing.T, names map[string]bool, now time.Time, far, kept silence) {
	t.Helper()
	dir := t.TempDir()
	raw, err := json.Marshal([]silence{far, kept})
	if err != nil {
		t.Fatal(err)
	}
	path := silenceAt(t, dir)
	if writeErr := os.WriteFile(path, raw, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	var logs bytes.Buffer
	store := loadSilences(dir, names, testClock(now), slog.New(slog.NewJSONHandler(&logs, nil)))
	if _, ok := store.active(far.Target, now); ok {
		t.Fatal("silence ending more than 24 hours from now was applied")
	}
	got, ok := store.active(kept.Target, now)
	if !ok || got.Reason != kept.Reason || !got.EndsAt.Equal(kept.EndsAt) {
		t.Fatalf("valid entry %+v ok=%v", got, ok)
	}
	out := logs.String()
	const why = "ends_at is more than 24 hours from now"
	if !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "skipping silence in "+silencesFileName) ||
		!strings.Contains(out, far.Target) || !strings.Contains(out, why) {
		t.Fatalf("log %s", out)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(raw, after) {
		t.Fatal("file was rewritten while loading")
	}
}

func assertUndecodableEntrySkipped(t *testing.T, names map[string]bool, now time.Time, valid silence) {
	t.Helper()
	dir := t.TempDir()
	also := valid
	also.Target = "nas"
	good, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	next, err := json.Marshal(also)
	if err != nil {
		t.Fatal(err)
	}
	const badTarget = "db"
	bad := `{"target":"` + badTarget +
		`","reason":"disk replace","created_by":42,` +
		`"created_at":"` + now.Format(time.RFC3339) +
		`","ends_at":"` + now.Add(2*time.Hour).Format(time.RFC3339) + `"}`
	raw := []byte("[" + string(good) + "," + bad + "," + string(next) + "]")
	path := silenceAt(t, dir)
	if writeErr := os.WriteFile(path, raw, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	listed := maps.Clone(names)
	listed[badTarget] = true
	var logs bytes.Buffer
	store := loadSilences(dir, listed, testClock(now), slog.New(slog.NewJSONHandler(&logs, nil)))
	for _, entry := range []silence{valid, also} {
		got, ok := store.active(entry.Target, now)
		if !ok || got.Reason != entry.Reason || !got.EndsAt.Equal(entry.EndsAt) {
			t.Fatalf("valid entry %s %+v ok=%v", entry.Target, got, ok)
		}
	}
	if _, active := store.active(badTarget, now); active {
		t.Fatal("undecodable entry was applied")
	}
	out := logs.String()
	if !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "skipping silence in "+silencesFileName) ||
		!strings.Contains(out, badTarget) || !strings.Contains(out, "cannot decode") {
		t.Fatalf("log %s", out)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(raw, after) {
		t.Fatal("file was rewritten while loading")
	}
}

func assertLoadMissing(t *testing.T, names map[string]bool, now time.Time) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	store := loadSilences(t.TempDir(), names, testClock(now), log)
	if store.activeCount(now) != 0 || logs.Len() != 0 {
		t.Fatalf("count %d log %s", store.activeCount(now), logs.String())
	}
}

func assertLoadUndecodable(t *testing.T, names map[string]bool, now time.Time) {
	t.Helper()
	dir := t.TempDir()
	path := silenceAt(t, dir)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	store := loadSilences(dir, names, testClock(now), log)
	if store.activeCount(now) != 0 {
		t.Fatal("corrupt file silenced a target")
	}
	out := logs.String()
	if !strings.Contains(out, `"level":"ERROR"`) || !strings.Contains(out, silencesFileName) ||
		!strings.Contains(out, path) {
		t.Fatalf("log %s", out)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("corrupt file was rewritten")
	}
}

func assertLoadValid(t *testing.T, names map[string]bool, now time.Time, valid silence) {
	t.Helper()
	dir := t.TempDir()
	raw, err := json.Marshal([]silence{valid})
	if err != nil {
		t.Fatal(err)
	}
	path := silenceAt(t, dir)
	if writeErr := os.WriteFile(path, raw, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	store := loadSilences(dir, names, testClock(now), slog.New(slog.DiscardHandler))
	got, ok := store.active("web", now)
	if !ok || got.Reason != valid.Reason || !got.EndsAt.Equal(valid.EndsAt) || got.CreatedBy != "ada" {
		t.Fatalf("loaded %+v ok=%v", got, ok)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(raw, after) {
		t.Fatalf("valid file changed: %s", after)
	}
}
