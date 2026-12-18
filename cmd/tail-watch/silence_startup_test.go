package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/tstest"
	"tailscale.com/tstime"
)

func TestSilenceStartupUIOff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := []byte("nope")
	path := filepath.Join(dir, silencesFileName)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	stat, _ := os.Stat(path)
	a, logs, reg := silenceStartupApp(t, dir, silenceStartupConfig(t), false, silenceClock(t, elevenAM()))
	if !a.loadStores(false, io.Discard) {
		t.Fatal("startup stopped")
	}
	if a.silences != nil {
		t.Fatal("silences loaded with the UI off")
	}
	if !strings.Contains(logs.String(), "UI is off") || !strings.Contains(logs.String(), "leaving it unread") {
		t.Fatalf("log %s", logs.String())
	}
	if strings.Contains(logs.String(), "cannot read") {
		t.Fatalf("file was read: %s", logs.String())
	}
	if _, ok := gatherSilenceGauge(t, reg); ok {
		t.Fatal("gauge registered with the UI off")
	}
	after, _ := os.ReadFile(path)
	stat2, _ := os.Stat(path)
	if !bytes.Equal(before, after) || !stat.ModTime().Equal(stat2.ModTime()) {
		t.Fatal("silences.json was modified")
	}
}

func TestSilenceStartupCorruptFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, silencesFileName)
	body := []byte("nope")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	a, logs, reg := silenceStartupApp(t, dir, silenceStartupConfig(t), true, silenceClock(t, elevenAM()))
	if !a.loadStores(false, io.Discard) {
		t.Fatal("startup stopped")
	}
	out := logs.String()
	if !strings.Contains(out, "cannot read "+silencesFileName) || !strings.Contains(out, path) ||
		!strings.Contains(out, `"level":"ERROR"`) {
		t.Fatalf("log %s", out)
	}
	if _, ok := a.silences.active("web", a.clock.Now()); ok || a.silences.activeCount(a.clock.Now()) != 0 {
		t.Fatal("corrupt file silenced a target")
	}
	got, ok := gatherSilenceGauge(t, reg)
	if !ok || got != 0 {
		t.Fatalf("gauge %v ok %v", got, ok)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("silences.json was rewritten")
	}
}

func TestSilenceStartupOnceSkipsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, silencesFileName)
	body := []byte("nope")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	a, logs, reg := silenceStartupApp(t, dir, silenceStartupConfig(t), true, silenceClock(t, elevenAM()))
	if !a.loadStores(true, io.Discard) {
		t.Fatal("startup stopped")
	}
	if a.silences != nil {
		t.Fatal("--once read silences.json")
	}
	if strings.Contains(logs.String(), silencesFileName) {
		t.Fatalf("log %s", logs.String())
	}
	if _, ok := gatherSilenceGauge(t, reg); ok {
		t.Fatal("gauge registered under --once")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("silences.json was modified")
	}
}

func TestSilenceSurvivesRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := saveDynamic(dir, []dynamicTarget{dynT("cam", "10.1.0.8", "tcp:9")}); err != nil {
		t.Fatal(err)
	}
	cfg := silenceStartupConfig(t)
	learned := cfg.Targets[0]
	learned.Name = "learned"
	learned.Implicit = true
	cfg.Targets = append(cfg.Targets, learned)
	noon := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	created := noon.Add(-2 * time.Hour)
	writeSilences(t, dir, []silence{
		{Target: "web", Reason: "patch window", CreatedBy: "ada", CreatedAt: created, EndsAt: noon},
		{Target: "cam", Reason: "camera work", CreatedBy: "ada", CreatedAt: created, EndsAt: noon},
		{Target: "learned", Reason: "router work", CreatedBy: "ada", CreatedAt: created, EndsAt: noon},
	})
	path := filepath.Join(dir, silencesFileName)
	before, _ := os.ReadFile(path)
	a, logs, _ := silenceStartupApp(t, dir, cfg, true, silenceClock(t, elevenAM()))
	if !a.loadStores(false, io.Discard) {
		t.Fatal("startup stopped")
	}
	for _, name := range []string{"web", "cam"} {
		sil, ok := a.silences.active(name, a.clock.Now())
		if !ok || !sil.EndsAt.Equal(noon) {
			t.Fatalf("%s silence %+v ok %v", name, sil, ok)
		}
	}
	if _, ok := a.silences.active("learned", a.clock.Now()); ok {
		t.Fatal("implicit target was silenced")
	}
	if !strings.Contains(logs.String(), "learned") || !strings.Contains(logs.String(), "skipping silence") {
		t.Fatalf("log %s", logs.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("silences.json was rewritten")
	}
	mux := http.NewServeMux()
	a.mountMonitorUI(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/silences", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"target":"web"`) || !strings.Contains(body, `"target":"cam"`) ||
		strings.Contains(body, "learned") || !strings.Contains(body, "2026-04-02T12:00:00Z") {
		t.Fatalf("body %s", body)
	}
}

func TestSilenceStoreReachesNotifier(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TW_SILENCE_STARTUP_URL", "http://127.0.0.1:9/hook")
	cfg, err := parseConfig([]byte(`
collector: {ui: true}
defaults: {interval: 20s, timeout: 4s}
targets:
  - {name: web, addr: 127.0.0.1, checks: ['tcp:9']}
sinks:
  - {name: hook, type: webhook, url_env: TW_SILENCE_STARTUP_URL}
`))
	if err != nil {
		t.Fatal(err)
	}
	noon := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	writeSilences(t, dir, []silence{{
		Target: "web", Reason: "patch window", CreatedBy: "ada",
		CreatedAt: noon.Add(-2 * time.Hour), EndsAt: noon,
	}})
	a, _, _ := silenceStartupApp(t, dir, cfg, true, silenceClock(t, elevenAM()))
	if !a.loadStores(false, io.Discard) {
		t.Fatal("startup stopped")
	}
	if buildErr := a.buildNotifier(); buildErr != nil {
		t.Fatal(buildErr)
	}
	if a.notify == nil || a.notify.cfg.Silences != a.silences {
		t.Fatal("notifier did not receive the silence store")
	}
	if _, ok := a.notify.cfg.Silences.active("web", a.clock.Now()); !ok {
		t.Fatal("notifier store does not silence web")
	}
}

func TestSilenceActiveGauge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg, err := parseConfig([]byte(`
collector: {ui: true}
defaults: {interval: 20s, timeout: 4s}
targets:
  - {name: web, addr: 127.0.0.1, checks: ['tcp:9']}
  - {name: db, addr: 127.0.0.1, checks: ['tcp:9']}
`))
	if err != nil {
		t.Fatal(err)
	}
	start := elevenAM()
	writeSilences(t, dir, []silence{
		{Target: "web", Reason: "patch window", CreatedBy: "ada", CreatedAt: start, EndsAt: start.Add(time.Hour)},
		{Target: "db", Reason: "backup", CreatedBy: "ada", CreatedAt: start, EndsAt: start.Add(2 * time.Hour)},
	})
	clk := silenceClock(t, start)
	a, _, reg := silenceStartupApp(t, dir, cfg, true, clk)
	if !a.loadStores(false, io.Discard) {
		t.Fatal("startup stopped")
	}
	got, ok := gatherSilenceGauge(t, reg)
	if !ok || got != 2 {
		t.Fatalf("gauge %v ok %v", got, ok)
	}
	clk.Advance(90 * time.Minute)
	got, ok = gatherSilenceGauge(t, reg)
	if !ok || got != 1 {
		t.Fatalf("after one expiry gauge %v ok %v", got, ok)
	}
}

func elevenAM() time.Time {
	return time.Date(2026, 4, 2, 11, 0, 0, 0, time.UTC)
}

func silenceClock(t *testing.T, at time.Time) *tstest.Clock {
	t.Helper()
	return tstest.NewClock(tstest.ClockOpts{
		Start: at, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
	})
}

func silenceStartupConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := parseConfig([]byte(`
collector: {ui: true}
defaults: {interval: 20s, timeout: 4s}
targets:
  - {name: web, addr: 127.0.0.1, checks: ['tcp:9']}
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func silenceStartupApp(
	t *testing.T, dir string, cfg *Config, ui bool, clk tstime.Clock,
) (*app, *bytes.Buffer, *prometheus.Registry) {
	t.Helper()
	cfg.Collector.StateDir = dir
	var logs bytes.Buffer
	reg := prometheus.NewRegistry()
	a := new(app)
	a.cfg = cfg
	a.log = slog.New(slog.NewJSONHandler(&logs, nil))
	a.clock = clk
	a.ui = ui
	a.metrics = reg
	return a, &logs, reg
}

func writeSilences(t *testing.T, dir string, items []silence) {
	t.Helper()
	b, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(filepath.Join(dir, silencesFileName), append(b, '\n'), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
}

func gatherSilenceGauge(t *testing.T, g prometheus.Gatherer) (float64, bool) {
	t.Helper()
	families, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range families {
		if fam.GetName() != "tailwatch_silences_active" || len(fam.GetMetric()) == 0 {
			continue
		}
		return fam.GetMetric()[0].GetGauge().GetValue(), true
	}
	return 0, false
}
