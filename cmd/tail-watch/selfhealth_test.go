package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"tailscale.com/health"
	"tailscale.com/ipn"
	"tailscale.com/tsconst"
	"tailscale.com/tstest"
	"tailscale.com/tstime"
)

func TestCollectorRawImpaired(t *testing.T) {
	t.Parallel()
	watched := []string{
		tsconst.HealthWarnableNotInMapPoll,
		tsconst.HealthWarnableMapResponseTimeout,
		tsconst.HealthWarnableNoDERPConnection,
		tsconst.HealthWarnableUpdateAvailable,
	}
	tests := []struct {
		name        string
		unreachable bool
		state       ipn.State
		warnings    []string
		want        bool
	}{
		{name: "running clear", unreachable: false, state: ipn.Running, warnings: nil, want: false},
		{name: "unreachable", unreachable: true, state: ipn.Running, warnings: nil, want: true},
		{name: "no state", unreachable: false, state: ipn.NoState, warnings: nil, want: true},
		{name: "in use", unreachable: false, state: ipn.InUseOtherUser, warnings: nil, want: true},
		{name: "needs login", unreachable: false, state: ipn.NeedsLogin, warnings: nil, want: true},
		{name: "needs machine auth", unreachable: false, state: ipn.NeedsMachineAuth, warnings: nil, want: true},
		{name: "stopped", unreachable: false, state: ipn.Stopped, warnings: nil, want: true},
		{name: "starting", unreachable: false, state: ipn.Starting, warnings: nil, want: true},
		{
			name: "network-status", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableNetworkStatus}, want: true,
		},
		{
			name: "no-derp-home", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableNoDERPHome}, want: true,
		},
		{
			name: "login-state", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableLoginState}, want: true,
		},
		{
			name: "wantrunning-false", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableWantRunningFalse}, want: true,
		},
		{
			name: "warming-up", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableWarmingUp}, want: true,
		},
		{
			name: "watched only", unreachable: false, state: ipn.Running,
			warnings: watched, want: false,
		},
		{
			name: "watched plus impairing", unreachable: false, state: ipn.Running,
			warnings: []string{tsconst.HealthWarnableNotInMapPoll, tsconst.HealthWarnableNoDERPHome},
			want:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := collectorRawImpaired(tt.unreachable, tt.state, tt.warnings)
			if got != tt.want {
				t.Fatalf("impaired %v, want %v", got, tt.want)
			}
		})
	}
}

func TestImpairmentError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		unreachable bool
		state       ipn.State
		warnings    []string
		wantText    string
		wantState   string
		wantCodes   []string
	}{
		{
			name: "unreachable drops other reasons", unreachable: true, state: ipn.NeedsLogin,
			warnings:  []string{tsconst.HealthWarnableLoginState},
			wantText:  reasonUnreachable,
			wantState: tailscaledUnreachable,
			wantCodes: []string{},
		},
		{
			name: "logged out", unreachable: false, state: ipn.NeedsLogin,
			warnings:  []string{tsconst.HealthWarnableLoginState},
			wantText:  "tailscaled state NeedsLogin; health warning login-state",
			wantState: "NeedsLogin",
			wantCodes: []string{tsconst.HealthWarnableLoginState},
		},
		{
			name: "warnings sorted", unreachable: false, state: ipn.Running,
			warnings:  []string{tsconst.HealthWarnableWarmingUp, tsconst.HealthWarnableNetworkStatus},
			wantText:  "health warning network-status; health warning warming-up",
			wantState: "Running",
			wantCodes: []string{tsconst.HealthWarnableNetworkStatus, tsconst.HealthWarnableWarmingUp},
		},
		{
			name: "state only", unreachable: false, state: ipn.Stopped,
			warnings: nil, wantText: "tailscaled state Stopped", wantState: "Stopped", wantCodes: []string{},
		},
		{
			name: "clear", unreachable: false, state: ipn.Running,
			warnings: nil, wantText: "", wantState: "Running", wantCodes: []string{},
		},
		{
			name: "watched ignored", unreachable: false, state: ipn.Running,
			warnings:  []string{tsconst.HealthWarnableNotInMapPoll, tsconst.HealthWarnableUpdateAvailable},
			wantText:  "",
			wantState: "Running",
			wantCodes: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			text, state, codes := impairmentError(tt.unreachable, tt.state, tt.warnings)
			if text != tt.wantText || state != tt.wantState || !slices.Equal(codes, tt.wantCodes) {
				t.Fatalf(
					"got (%q, %q, %v), want (%q, %q, %v)",
					text,
					state,
					codes,
					tt.wantText,
					tt.wantState,
					tt.wantCodes,
				)
			}
		})
	}
}

func TestSelfHealthImpairingConditions(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		note  ipn.Notify
		gauge string
	}{
		{name: "needs login", note: healthNotify(ipn.NeedsLogin), gauge: "NeedsLogin"},
		{name: "no state", note: healthNotify(ipn.NoState), gauge: "NoState"},
		{name: "in use", note: healthNotify(ipn.InUseOtherUser), gauge: "InUseOtherUser"},
		{name: "needs machine auth", note: healthNotify(ipn.NeedsMachineAuth), gauge: "NeedsMachineAuth"},
		{name: "stopped", note: healthNotify(ipn.Stopped), gauge: "Stopped"},
		{name: "starting", note: healthNotify(ipn.Starting), gauge: "Starting"},
		{
			name:  "network-status",
			note:  healthNotify(ipn.Running, tsconst.HealthWarnableNetworkStatus),
			gauge: "Running",
		},
		{name: "no-derp-home", note: healthNotify(ipn.Running, tsconst.HealthWarnableNoDERPHome), gauge: "Running"},
		{name: "login-state", note: healthNotify(ipn.Running, tsconst.HealthWarnableLoginState), gauge: "Running"},
		{
			name:  "wantrunning-false",
			note:  healthNotify(ipn.Running, tsconst.HealthWarnableWantRunningFalse),
			gauge: "Running",
		},
		{name: "warming-up", note: healthNotify(ipn.Running, tsconst.HealthWarnableWarmingUp), gauge: "Running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newHealthFixture(t, start)
			if got := testutil.ToFloat64(f.h.impaired); got != 0 {
				t.Fatalf("impaired before watch = %v", got)
			}
			f.apply(tt.note)
			if got := testutil.ToFloat64(f.h.impaired); got != 1 {
				t.Fatalf("impaired = %v", got)
			}
			if got := testutil.ToFloat64(f.h.states.WithLabelValues(tt.gauge)); got != 1 {
				t.Fatalf("state %s = %v", tt.gauge, got)
			}
		})
	}
}

func TestSelfHealthWatchedWarnings(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		code   string
		metric bool
	}{
		{name: "not-in-map-poll", code: tsconst.HealthWarnableNotInMapPoll, metric: true},
		{name: "mapresponse-timeout", code: tsconst.HealthWarnableMapResponseTimeout, metric: true},
		{name: "no-derp-connection", code: tsconst.HealthWarnableNoDERPConnection, metric: true},
		{name: "update-available", code: tsconst.HealthWarnableUpdateAvailable, metric: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newHealthFixture(t, start)
			f.apply(healthNotify(ipn.Running, tt.code))
			if got := testutil.ToFloat64(f.h.impaired); got != 0 {
				t.Fatalf("impaired = %v", got)
			}
			if len(f.order.snapshot()) != 0 {
				t.Fatalf("alerter called: %v", f.order.snapshot())
			}
			if !tt.metric {
				if healthGathered(t, f.reg, tt.code) {
					t.Fatalf("series for %s", tt.code)
				}
				return
			}
			if got := testutil.ToFloat64(f.h.warns.WithLabelValues(tt.code)); got != 1 {
				t.Fatalf("warning %s = %v", tt.code, got)
			}
		})
	}
}

func TestSelfHealthSettle(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 9, 50, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.Stopped))
	f.advance(10 * time.Minute)
	f.apply(healthNotify(ipn.Running))
	f.advance(collectorSettle - time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 1 {
		t.Fatalf("impaired with 1s of settle left = %v", got)
	}
	f.advance(time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 0 {
		t.Fatalf("impaired at +30s = %v", got)
	}
	if !f.clock.Now().Equal(start.Add(10*time.Minute + collectorSettle)) {
		t.Fatalf("now = %s", f.clock.Now())
	}
}

func TestSelfHealthWarningReturns(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 9, 50, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.Stopped))
	f.advance(10 * time.Minute)
	f.apply(healthNotify(ipn.Running))
	f.advance(10 * time.Second)
	f.apply(healthNotify(ipn.Running, tsconst.HealthWarnableNoDERPHome))
	f.advance(10 * time.Second)
	f.apply(healthNotify(ipn.Running))
	f.advance(collectorSettle - time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 1 {
		t.Fatalf("impaired before 10:00:50 = %v", got)
	}
	f.advance(time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 0 {
		t.Fatalf("impaired at 10:00:50 = %v", got)
	}
	if !f.clock.Now().Equal(time.Date(2026, 4, 2, 10, 0, 50, 0, time.UTC)) {
		t.Fatalf("now = %s", f.clock.Now())
	}
	trueN, falseN := f.al.counts()
	if trueN != 1 || falseN != 1 {
		t.Fatalf("alerter on/off = %d/%d", trueN, falseN)
	}
}

func TestSelfHealthAnnounce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.al.setHeld([]string{"nyc-nas", "nyc-router"})
	f.apply(healthNotify(ipn.NeedsLogin, tsconst.HealthWarnableLoginState))
	f.advance(impairedEventDelay - time.Second)
	if n := len(f.nt.impairedNotes()); n != 0 {
		t.Fatalf("impaired events before the minute: %d", n)
	}
	f.advance(time.Second)
	notes := f.nt.impairedNotes()
	if len(notes) != 1 {
		t.Fatalf("impaired events = %d", len(notes))
	}
	want := collectorNote{
		since:    start,
		errText:  "tailscaled state NeedsLogin; health warning login-state",
		state:    "NeedsLogin",
		warnings: []string{tsconst.HealthWarnableLoginState},
		deps:     []string{"nyc-nas", "nyc-router"},
	}
	if !notes[0].equal(want) {
		t.Fatalf("note = %+v", notes[0])
	}
}

func TestSelfHealthOverdueSettleBeforeAnnounce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.Stopped))
	f.advance(10 * time.Second)
	f.apply(healthNotify(ipn.Running))
	f.advance(2 * time.Minute)
	if n := len(f.nt.impairedNotes()) + len(f.nt.recoveredNotes()); n != 0 {
		t.Fatalf("collector events = %d, want none", n)
	}
	if got := testutil.ToFloat64(f.h.impaired); got != 0 {
		t.Fatalf("impaired after the jump = %v", got)
	}
}

func TestSelfHealthEqualDeadlinesAnnounceFirst(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.Stopped))
	f.advance(30 * time.Second)
	f.apply(healthNotify(ipn.Running))
	f.advance(2 * time.Minute)
	if len(f.nt.impairedNotes()) != 1 || len(f.nt.recoveredNotes()) != 1 {
		t.Fatalf("impaired %d recovered %d, want 1 and 1", len(f.nt.impairedNotes()), len(f.nt.recoveredNotes()))
	}
	impairedAt, recoveredAt := -1, -1
	for i, line := range f.order.snapshot() {
		switch line {
		case "notifier impaired":
			impairedAt = i
		case "notifier recovered":
			recoveredAt = i
		}
	}
	if impairedAt < 0 || recoveredAt < impairedAt {
		t.Fatalf("order = %v", f.order.snapshot())
	}
}

// stopArmedTimer stops timer when it is still armed for want.
// The caller holds h.mu.
func stopArmedTimer(timer tstime.TimerController, at, want time.Time) bool {
	if timer == nil || !at.Equal(want) {
		return false
	}
	return timer.Stop()
}

// overdueSettleStopped announces one impairment, clears it, and stops the
// settle timer. The clock then passes that deadline without the callback.
// It returns the announced note and the time the next event runs.
func overdueSettleStopped(t *testing.T) (*healthFixture, collectorNote, time.Time) {
	t.Helper()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	t.Cleanup(f.h.stopTimers)
	f.apply(healthNotify(ipn.Stopped))
	f.advance(impairedEventDelay)
	notes := f.nt.impairedNotes()
	if len(notes) != 1 || !notes[0].since.Equal(start) || notes[0].state != "Stopped" {
		t.Fatalf("impaired = %+v", notes)
	}
	f.apply(healthNotify(ipn.Running))
	cleared := f.clock.Now()
	f.h.mu.Lock()
	stopped := stopArmedTimer(f.h.settleTimer, f.h.settleAt, cleared.Add(collectorSettle))
	f.h.mu.Unlock()
	if !stopped {
		t.Fatal("settle timer was not armed")
	}
	f.clock.Advance(collectorSettle + time.Second)
	f.h.callbacks.Wait()
	if len(f.nt.recoveredNotes()) != 0 || testutil.ToFloat64(f.h.impaired) != 1 {
		t.Fatal("settle callback ran after its timer was stopped")
	}
	return f, notes[0], f.clock.Now()
}

// checkOverdueRecoveryOrder fails unless the overdue settle reaches the
// notifier and SetCollectorImpaired(false) before the new
// SetCollectorImpaired(true). The alerter then ends impaired. The false
// call's flag is already true because the replacement was absorbed first.
func checkOverdueRecoveryOrder(t *testing.T, f *healthFixture) {
	t.Helper()
	want := []string{
		"alerter true flag true",
		"held",
		"notifier impaired",
		"alerter false flag true",
		"notifier recovered",
		"alerter true flag true",
	}
	if got := f.order.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// The next impairing note must not swallow a recovery whose settle callback
// has not run.
func TestSelfHealthOverdueSettleBeforeNextImpairment(t *testing.T) {
	t.Parallel()
	f, first, arrived := overdueSettleStopped(t)
	f.apply(healthNotify(ipn.NeedsLogin))
	checkOverdueRecoveryOrder(t, f)
	got := f.nt.recoveredNotes()
	if len(got) != 1 || !got[0].since.Equal(first.since) || got[0].errText != first.errText ||
		got[0].state != first.state {
		t.Fatalf("recovered = %+v, want the first impairment %+v", got, first)
	}
	f.h.mu.Lock()
	since, effective, announced := f.h.since, f.h.effective, f.h.announced
	f.h.mu.Unlock()
	if !effective || announced || !since.Equal(arrived) {
		t.Fatalf(
			"effective %v announced %v since %s, want a new impairment at %s",
			effective, announced, since, arrived,
		)
	}
	f.advance(impairedEventDelay - time.Second)
	if n := len(f.nt.impairedNotes()); n != 1 {
		t.Fatalf("impaired before the new minute = %d", n)
	}
	f.advance(time.Second)
	second := f.nt.impairedNotes()
	if len(second) != 2 || !second[1].since.Equal(arrived) || second[1].state != "NeedsLogin" {
		t.Fatalf("second impaired = %+v, want since %s", second, arrived)
	}
}

// A lost bus must not swallow a recovery whose settle callback has not run.
func TestSelfHealthOverdueSettleBeforeUnreachable(t *testing.T) {
	t.Parallel()
	f, first, arrived := overdueSettleStopped(t)
	f.h.markUnreachable()
	checkOverdueRecoveryOrder(t, f)
	got := f.nt.recoveredNotes()
	if len(got) != 1 || !got[0].since.Equal(first.since) || got[0].errText != first.errText ||
		got[0].state != first.state {
		t.Fatalf("recovered = %+v, want the first impairment %+v", got, first)
	}
	f.h.mu.Lock()
	since, effective, announced := f.h.since, f.h.effective, f.h.announced
	f.h.mu.Unlock()
	if !effective || announced || !since.Equal(arrived) {
		t.Fatalf(
			"effective %v announced %v since %s, want a new impairment at %s",
			effective, announced, since, arrived,
		)
	}
}

// overdueAnnounceStopped impairs the collector and stops the announce timer.
// The clock then passes that deadline without the callback.
func overdueAnnounceStopped(t *testing.T, impair func(*healthFixture)) (*healthFixture, time.Time) {
	t.Helper()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	t.Cleanup(f.h.stopTimers)
	impair(f)
	f.h.mu.Lock()
	stopped := stopArmedTimer(f.h.announceTimer, f.h.announceAt, start.Add(impairedEventDelay))
	f.h.mu.Unlock()
	if !stopped {
		t.Fatal("announce timer was not armed")
	}
	f.clock.Advance(impairedEventDelay + time.Second)
	f.h.callbacks.Wait()
	if n := len(f.nt.impairedNotes()); n != 0 {
		t.Fatalf("announce callback ran after its timer was stopped: %d events", n)
	}
	return f, start
}

// An overdue announce keeps the report from when it came due. A later
// impairing note must not replace it.
func TestSelfHealthOverdueAnnounceBeforeNewNote(t *testing.T) {
	t.Parallel()
	f, start := overdueAnnounceStopped(t, func(f *healthFixture) {
		f.apply(healthNotify(ipn.Stopped))
	})
	f.apply(healthNotify(ipn.NeedsLogin))
	want := collectorNote{
		since:    start,
		errText:  "tailscaled state Stopped",
		state:    "Stopped",
		warnings: []string{},
		deps:     nil,
	}
	notes := f.nt.impairedNotes()
	if len(notes) != 1 || !notes[0].equal(want) {
		t.Fatalf("impaired = %+v, want %+v", notes, want)
	}
}

// A repeated lost bus still delivers an announce that was already due.
func TestSelfHealthOverdueAnnounceWhileUnreachable(t *testing.T) {
	t.Parallel()
	f, start := overdueAnnounceStopped(t, func(f *healthFixture) {
		f.h.markUnreachable()
	})
	f.h.markUnreachable()
	want := collectorNote{
		since:    start,
		errText:  reasonUnreachable,
		state:    tailscaledUnreachable,
		warnings: []string{},
		deps:     nil,
	}
	notes := f.nt.impairedNotes()
	if len(notes) != 1 || !notes[0].equal(want) {
		t.Fatalf("impaired = %+v, want %+v", notes, want)
	}
}

func TestSelfHealthShortRestart(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.h.markUnreachable()
	f.advance(10 * time.Second)
	f.h.apply(healthNotify(ipn.Running), true)
	f.advance(collectorSettle - time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 1 {
		t.Fatalf("impaired before settle = %v", got)
	}
	f.advance(time.Second)
	if got := testutil.ToFloat64(f.h.impaired); got != 0 {
		t.Fatalf("impaired after settle = %v", got)
	}
	if n := len(f.nt.impairedNotes()) + len(f.nt.recoveredNotes()); n != 0 {
		t.Fatalf("events = %d", n)
	}
}

func TestSelfHealthReasonsThroughSettle(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.al.setReleased([]string{"nyc-nas"})
	f.apply(healthNotify(ipn.NeedsLogin, tsconst.HealthWarnableLoginState))
	f.advance(50 * time.Second)
	f.apply(healthNotify(ipn.Running))
	f.advance(10 * time.Second)
	notes := f.nt.impairedNotes()
	if len(notes) != 1 || notes[0].errText != "tailscaled state NeedsLogin; health warning login-state" {
		t.Fatalf("impaired during settle = %+v", notes)
	}
	f.advance(20 * time.Second)
	got := f.nt.recoveredNotes()
	if len(got) != 1 || got[0].errText != notes[0].errText || !slices.Equal(got[0].deps, []string{"nyc-nas"}) {
		t.Fatalf("recovered = %+v", got)
	}
}

func TestSelfHealthRecoveredRepeatsAnnounced(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.NeedsLogin))
	f.advance(impairedEventDelay + time.Second)
	impaired := f.nt.impairedNotes()
	if len(impaired) != 1 || impaired[0].state != "NeedsLogin" {
		t.Fatalf("impaired = %+v", impaired)
	}
	f.apply(healthNotify(ipn.Stopped))
	f.apply(healthNotify(ipn.Running))
	f.advance(collectorSettle + time.Second)
	got := f.nt.recoveredNotes()
	if len(got) != 1 || got[0].errText != impaired[0].errText || got[0].state != impaired[0].state ||
		!slices.Equal(got[0].warnings, impaired[0].warnings) {
		t.Fatalf("recovered = %+v, impaired = %+v", got, impaired)
	}
}

func TestSelfHealthCallOrder(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.al.setHeld([]string{"nyc-router"})
	f.al.setReleased([]string{"nyc-router"})
	f.apply(healthNotify(ipn.Stopped))
	f.advance(impairedEventDelay)
	f.apply(healthNotify(ipn.Running))
	f.advance(collectorSettle)
	want := []string{
		"alerter true flag true",
		"held",
		"notifier impaired",
		"alerter false flag false",
		"notifier recovered",
	}
	if got := f.order.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("order = %v", got)
	}
}

func TestSelfHealthSerializesRecoveryAndReimpair(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clock := tstest.NewClock(tstest.ClockOpts{
		Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
	})
	al := &gateAlerter{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		mu:      sync.Mutex{},
		calls:   nil,
	}
	h := newSelfHealth(selfHealthConfig{
		Log:        nil,
		Clock:      clock,
		Watch:      nil,
		Alerter:    al,
		Notifier:   nil,
		Registerer: prometheus.NewRegistry(),
		Restored:   nil,
	})
	// Cleanup is last-in first-out, so the gate opens before stopTimers waits.
	releaseGate := sync.OnceFunc(func() { close(al.release) })
	t.Cleanup(h.stopTimers)
	t.Cleanup(releaseGate)
	h.apply(healthNotify(ipn.Stopped), false)
	h.apply(healthNotify(ipn.Running), false)
	clock.Advance(collectorSettle)
	select {
	case <-al.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not reach SetCollectorImpaired")
	}
	done := make(chan struct{})
	go func() {
		h.apply(healthNotify(ipn.Stopped), false)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("apply returned while recovery held the alerter")
	case <-time.After(50 * time.Millisecond):
	}
	releaseGate()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("apply did not return")
	}
	al.mu.Lock()
	calls := slices.Clone(al.calls)
	al.mu.Unlock()
	if len(calls) < 2 || calls[len(calls)-2] != false || calls[len(calls)-1] != true {
		t.Fatalf("calls = %v, want an ending false, true", calls)
	}
}

func TestSelfHealthLogs(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	f.apply(healthNotify(ipn.Stopped))
	if !bytes.Contains(f.logBytes(), []byte(logCollectorImpaired)) ||
		!bytes.Contains(f.logBytes(), []byte("tailscaled state Stopped")) {
		t.Fatalf("impaired log = %s", f.logBytes())
	}
	f.apply(healthNotify(ipn.Running))
	f.advance(collectorSettle)
	text := f.logBytes()
	if !bytes.Contains(text, []byte(logCollectorRecovered)) || !bytes.Contains(text, []byte("released=0")) {
		t.Fatalf("recovered log = %s", text)
	}
}

func TestSelfHealthMetrics(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	for _, name := range tailscaledStateNames() {
		want := 0.0
		if name == "Running" {
			want = 1
		}
		if got := testutil.ToFloat64(f.h.states.WithLabelValues(name)); got != want {
			t.Fatalf("initial %s = %v", name, got)
		}
	}
	for _, code := range healthWarningSeries() {
		if got := testutil.ToFloat64(f.h.warns.WithLabelValues(string(code))); got != 0 {
			t.Fatalf("initial warning %s = %v", code, got)
		}
	}
	f.apply(healthNotify(ipn.NeedsLogin, tsconst.HealthWarnableLoginState))
	if got := testutil.ToFloat64(f.h.impaired); got != 1 {
		t.Fatalf("impaired = %v", got)
	}
	if got := testutil.ToFloat64(f.h.states.WithLabelValues("NeedsLogin")); got != 1 {
		t.Fatalf("NeedsLogin = %v", got)
	}
	if got := testutil.ToFloat64(f.h.states.WithLabelValues("Running")); got != 0 {
		t.Fatalf("Running = %v", got)
	}
	if got := testutil.ToFloat64(f.h.warns.WithLabelValues(tsconst.HealthWarnableLoginState)); got != 1 {
		t.Fatalf("login-state = %v", got)
	}
	f.h.markUnreachable()
	if got := testutil.ToFloat64(f.h.states.WithLabelValues(tailscaledUnreachable)); got != 1 {
		t.Fatalf("Unreachable = %v", got)
	}
	for _, name := range tailscaledStateNames() {
		if name == tailscaledUnreachable {
			continue
		}
		if got := testutil.ToFloat64(f.h.states.WithLabelValues(name)); got != 0 {
			t.Fatalf("state %s while unreachable = %v", name, got)
		}
	}
	if got := testutil.ToFloat64(f.h.warns.WithLabelValues(tsconst.HealthWarnableLoginState)); got != 0 {
		t.Fatalf("warning while unreachable = %v", got)
	}
}

func TestSelfHealthOneSubscription(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	f := newHealthFixture(t, start)
	notes := make(chan ipn.Notify, 2)
	changed := make(chan struct{}, 4)
	var watches atomic.Int32
	f.h.log = slog.New(signalLog(changed, f.logs))
	f.h.watch = func(_ context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
		watches.Add(1)
		stateBit, healthBit := healthWatchBits(mask)
		if !stateBit || !healthBit {
			t.Errorf("mask = %v, NotifyInitialState %v, NotifyInitialHealthState %v", mask, stateBit, healthBit)
		}
		return &gateWatch{ch: notes, done: nil}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	notes <- healthNotify(ipn.Stopped)
	notes <- healthNotify(ipn.Running)
	done := make(chan struct{})
	go func() {
		f.h.run(ctx)
		close(done)
	}()
	<-changed
	<-changed
	if got := watches.Load(); got != 1 {
		t.Fatalf("watches after both states = %d", got)
	}
	cancel()
	close(notes)
	<-done
	if got := watches.Load(); got != 1 {
		t.Fatalf("watches = %d", got)
	}
}

func TestSelfHealthReconnect(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clock := &armClock{
		Clock: tstest.NewClock(tstest.ClockOpts{
			Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
		}),
		armed: make(chan time.Duration, 4),
	}
	reg := prometheus.NewRegistry()
	order := &healthOrder{mu: sync.Mutex{}, lines: nil}
	al := &recordAlerter{
		order: order, flag: nil, calls: make(chan bool, 4),
		mu: sync.Mutex{}, held: nil, released: nil,
	}
	changed := make(chan struct{}, 4)
	logs := &lockedBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	h := newSelfHealth(selfHealthConfig{
		Log:        slog.New(signalLog(changed, logs)),
		Clock:      clock,
		Watch:      nil,
		Alerter:    al,
		Notifier:   nil,
		Registerer: reg,
		Restored:   nil,
	})
	al.flag = func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.effective
	}
	notes := make(chan ipn.Notify, 1)
	second := make(chan ipn.NotifyWatchOpt, 1)
	var n atomic.Int32
	h.watch = func(_ context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
		if n.Add(1) == 1 {
			return nil, errors.New("bus down")
		}
		second <- mask
		return &gateWatch{ch: notes, done: nil}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		close(notes)
	}()
	go h.run(ctx)
	if on := <-al.calls; !on {
		t.Fatal("first failure did not impair")
	}
	<-changed
	delay := <-clock.armed
	if delay > selfHealthBackoffMax+selfHealthBackoffMax/2 {
		t.Fatalf("backoff %s", delay)
	}
	clock.Advance(time.Second)
	mask := <-second
	stateBit, healthBit := healthWatchBits(mask)
	if !stateBit || !healthBit {
		t.Fatalf("mask = %v, NotifyInitialState %v, NotifyInitialHealthState %v", mask, stateBit, healthBit)
	}
	notes <- healthNotify(ipn.Running)
	<-changed
	if got := testutil.ToFloat64(h.states.WithLabelValues("Running")); got != 1 {
		t.Fatalf("Running = %v", got)
	}
	if got := testutil.ToFloat64(h.impaired); got != 1 {
		t.Fatalf("impaired during settle = %v", got)
	}
	clock.Advance(collectorSettle)
	h.callbacks.Wait()
	if got := testutil.ToFloat64(h.impaired); got != 0 {
		t.Fatalf("impaired after reseed settle = %v", got)
	}
}

func TestSelfHealthBackoffResetsAfterLongSession(t *testing.T) {
	t.Parallel()
	// util/backoff's unexported initial delay is 10ms, jittered by 0.5x to 1.5x.
	const (
		backoffInitial = 10 * time.Millisecond
		failAttempts   = 4
	)
	baseMin := backoffInitial / 2
	baseMax := backoffInitial * 3 / 2
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clock := &armClock{
		Clock: tstest.NewClock(tstest.ClockOpts{
			Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
		}),
		armed: make(chan time.Duration, 8),
	}
	session := make(chan struct{})
	drop := make(chan struct{})
	var calls atomic.Int32
	h := newSelfHealth(selfHealthConfig{
		Log:        nil,
		Clock:      clock,
		Watch:      nil,
		Alerter:    nil,
		Notifier:   nil,
		Registerer: prometheus.NewRegistry(),
		Restored:   nil,
	})
	h.watch = func(ctx context.Context, _ ipn.NotifyWatchOpt) (ipnWatch, error) {
		n := calls.Add(1)
		if n <= failAttempts {
			return nil, errors.New("bus down")
		}
		if n == failAttempts+1 {
			close(session)
			return &gateWatch{ch: nil, done: drop}, nil
		}
		return &gateWatch{ch: nil, done: ctx.Done()}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.run(ctx)
		close(done)
	}()
	var grown time.Duration
	for range failAttempts {
		d := waitArmed(t, clock.armed)
		if d > grown {
			grown = d
		}
		clock.Advance(d)
	}
	minGrown := time.Duration(failAttempts*failAttempts) * backoffInitial / 2
	if grown < minGrown {
		t.Fatalf("backoff grew to %s, want at least %s", grown, minGrown)
	}
	select {
	case <-session:
	case <-time.After(5 * time.Second):
		t.Fatal("long session did not start")
	}
	clock.Advance(selfHealthBackoffMax)
	close(drop)
	reset := waitArmed(t, clock.armed)
	if reset < baseMin || reset >= baseMax {
		t.Fatalf("reconnect backoff %s, want [%s, %s)", reset, baseMin, baseMax)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return")
	}
}

func waitArmed(t *testing.T, armed <-chan time.Duration) time.Duration {
	t.Helper()
	select {
	case d := <-armed:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("backoff timer was not armed")
		return 0
	}
}

type healthFixture struct {
	t     *testing.T
	clock *tstest.Clock
	h     *selfHealth
	al    *recordAlerter
	nt    *recordNotifier
	order *healthOrder
	reg   *prometheus.Registry
	logs  *lockedBuffer
}

func newHealthFixture(t *testing.T, start time.Time) *healthFixture {
	t.Helper()
	clock := tstest.NewClock(tstest.ClockOpts{
		Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
	})
	reg := prometheus.NewRegistry()
	order := &healthOrder{mu: sync.Mutex{}, lines: nil}
	al := &recordAlerter{
		order: order, flag: nil, calls: make(chan bool, 4),
		mu: sync.Mutex{}, held: nil, released: nil,
	}
	nt := &recordNotifier{order: order, mu: sync.Mutex{}, impaired: nil, recovered: nil}
	logs := &lockedBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	h := newSelfHealth(selfHealthConfig{
		Log: slog.New(
			slog.NewTextHandler(logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}),
		),
		Clock:      clock,
		Watch:      nil,
		Alerter:    al,
		Notifier:   nt,
		Registerer: reg,
		Restored:   nil,
	})
	al.flag = func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.effective
	}
	return &healthFixture{t: t, clock: clock, h: h, al: al, nt: nt, order: order, reg: reg, logs: logs}
}

func (f *healthFixture) apply(n ipn.Notify) {
	f.t.Helper()
	f.h.apply(n, false)
}

func (f *healthFixture) advance(d time.Duration) {
	f.t.Helper()
	f.clock.Advance(d)
	f.h.callbacks.Wait()
}

func (f *healthFixture) logBytes() []byte {
	f.logs.mu.Lock()
	defer f.logs.mu.Unlock()
	return slices.Clone(f.logs.buf.Bytes())
}

type healthOrder struct {
	mu    sync.Mutex
	lines []string
}

func (o *healthOrder) add(line string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lines = append(o.lines, line)
}

func (o *healthOrder) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.lines)
}

// gateAlerter records SetCollectorImpaired after a false call unblocks.
type gateAlerter struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	calls   []bool
}

func (a *gateAlerter) SetCollectorImpaired(on bool) []string {
	if !on {
		close(a.entered)
		<-a.release
	}
	a.mu.Lock()
	a.calls = append(a.calls, on)
	a.mu.Unlock()
	return nil
}

func (a *gateAlerter) CollectorHeld() []string { return nil }

type recordAlerter struct {
	order    *healthOrder
	flag     func() bool
	calls    chan bool
	mu       sync.Mutex
	held     []string
	released []string
}

func (a *recordAlerter) SetCollectorImpaired(on bool) []string {
	flag := false
	if a.flag != nil {
		flag = a.flag()
	}
	a.order.add(fmt.Sprintf("alerter %t flag %t", on, flag))
	select {
	case a.calls <- on:
	default:
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !on {
		return slices.Clone(a.released)
	}
	return nil
}

func (a *recordAlerter) CollectorHeld() []string {
	a.order.add("held")
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.held)
}

func (a *recordAlerter) setHeld(names []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.held = slices.Clone(names)
}

func (a *recordAlerter) setReleased(names []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.released = slices.Clone(names)
}

func (a *recordAlerter) counts() (int, int) {
	a.order.mu.Lock()
	defer a.order.mu.Unlock()
	on, off := 0, 0
	for _, line := range a.order.lines {
		switch line {
		case "alerter true flag true":
			on++
		case "alerter false flag false":
			off++
		}
	}
	return on, off
}

type collectorNote struct {
	since    time.Time
	errText  string
	state    string
	warnings []string
	deps     []string
}

func (n collectorNote) equal(other collectorNote) bool {
	return n.since.Equal(other.since) && n.errText == other.errText && n.state == other.state &&
		slices.Equal(n.warnings, other.warnings) && slices.Equal(n.deps, other.deps)
}

type recordNotifier struct {
	order     *healthOrder
	mu        sync.Mutex
	impaired  []collectorNote
	recovered []collectorNote
}

func (n *recordNotifier) collectorImpaired(since time.Time, errText, state string, warnings, deps []string) {
	n.order.add("notifier impaired")
	n.mu.Lock()
	defer n.mu.Unlock()
	n.impaired = append(n.impaired, collectorNote{
		since: since, errText: errText, state: state, warnings: slices.Clone(warnings), deps: slices.Clone(deps),
	})
}

func (n *recordNotifier) collectorRecovered(since time.Time, errText, state string, warnings, deps []string) {
	n.order.add("notifier recovered")
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recovered = append(n.recovered, collectorNote{
		since: since, errText: errText, state: state, warnings: slices.Clone(warnings), deps: slices.Clone(deps),
	})
}

func (n *recordNotifier) impairedNotes() []collectorNote {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.impaired)
}

func (n *recordNotifier) recoveredNotes() []collectorNote {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.recovered)
}

func healthNotify(state ipn.State, codes ...string) ipn.Notify {
	st := state
	return ipn.Notify{State: &st, Health: &health.State{Warnings: warnMap(codes...)}}
}

func warnMap(codes ...string) map[health.WarnableCode]health.UnhealthyState {
	if len(codes) == 0 {
		return nil
	}
	out := make(map[health.WarnableCode]health.UnhealthyState, len(codes))
	for _, code := range codes {
		out[health.WarnableCode(code)] = health.UnhealthyState{
			WarnableCode:        health.WarnableCode(code),
			Severity:            "",
			Title:               "",
			Text:                "",
			BrokenSince:         nil,
			Args:                nil,
			DependsOn:           nil,
			ImpactsConnectivity: false,
			PrimaryAction:       nil,
			ETag:                "",
		}
	}
	return out
}

func healthGathered(t *testing.T, reg *prometheus.Registry, code string) bool {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, fam := range families {
		if fam.GetName() != "tailwatch_tailscaled_health_warning" {
			continue
		}
		for _, metric := range fam.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "warnable" && label.GetValue() == code {
					return true
				}
			}
		}
	}
	return false
}

type gateWatch struct {
	ch   <-chan ipn.Notify
	done <-chan struct{}
}

func (w *gateWatch) Next() (ipn.Notify, error) {
	select {
	case <-w.done:
		return ipn.Notify{}, errors.New("closed")
	case n, ok := <-w.ch:
		if !ok {
			return ipn.Notify{}, errors.New("closed")
		}
		return n, nil
	}
}

func (w *gateWatch) Close() error { return nil }

type signalHandler struct {
	next slog.Handler
	ch   chan struct{}
}

func signalLog(ch chan struct{}, buf *lockedBuffer) slog.Handler {
	return &signalHandler{
		next: slog.NewTextHandler(
			buf,
			&slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil},
		),
		ch: ch,
	}
}

func (h *signalHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *signalHandler) Handle(ctx context.Context, rec slog.Record) error {
	err := h.next.Handle(ctx, rec)
	if rec.Message == logHealthChanged {
		h.ch <- struct{}{}
	}
	return err
}

func (h *signalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &signalHandler{next: h.next.WithAttrs(attrs), ch: h.ch}
}

func (h *signalHandler) WithGroup(name string) slog.Handler {
	return &signalHandler{next: h.next.WithGroup(name), ch: h.ch}
}

type armClock struct {
	*tstest.Clock

	armed chan time.Duration
}

func (c *armClock) Now() time.Time { return c.Clock.Now() }

func (c *armClock) Since(ts time.Time) time.Duration { return c.Clock.Since(ts) }

func (c *armClock) NewTimer(d time.Duration) (tstime.TimerController, <-chan time.Time) {
	timer, ch := c.Clock.NewTimer(d)
	c.armed <- d
	return timer, ch
}

func (c *armClock) NewTicker(d time.Duration) (tstime.TickerController, <-chan time.Time) {
	return c.Clock.NewTicker(d)
}

func (c *armClock) AfterFunc(d time.Duration, f func()) tstime.TimerController {
	return c.Clock.AfterFunc(d, f)
}
