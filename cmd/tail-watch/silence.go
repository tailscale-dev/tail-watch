package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"tailscale.com/tstime"
)

const (
	silencesFileName = "silences.json"
	maxSilence       = 24 * time.Hour
	maxSilenceReason = 200
)

// silence is one maintenance window for one target. Times are UTC at second
// precision. The same fields are stored in silences.json and returned by the
// silence API.
type silence struct {
	Target    string    `json:"target"`
	Reason    string    `json:"reason"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	EndsAt    time.Time `json:"ends_at"`
}

// silenceRequest is the body of POST /api/v1/silences. created_by is not a
// field, so a client cannot send one.
type silenceRequest struct {
	Target   string `json:"target"`
	Reason   string `json:"reason"`
	Duration string `json:"duration"`
	EndsAt   string `json:"ends_at"`
}

// silenceStore persists silences.json and publishes the set readers see.
// Writes hold mu, replace the file, then store a new immutable map in
// current. Readers, including the notifier, load current and do not take mu.
// A nil *silenceStore reports that nothing is silenced.
type silenceStore struct {
	mu    sync.Mutex
	dir   string
	clock tstime.Clock
	log   *slog.Logger
	// current is replaced as a whole and never mutated in place.
	current atomic.Pointer[map[string]silence]
}

// newSilenceStore publishes an empty set. A nil clock uses the wall clock
// and a nil logger discards.
func newSilenceStore(dir string, clock tstime.Clock, log *slog.Logger) *silenceStore {
	if clock == nil {
		clock = tstime.StdClock{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &silenceStore{
		mu:      sync.Mutex{},
		dir:     dir,
		clock:   clock,
		log:     log,
		current: atomic.Pointer[map[string]silence]{},
	}
	empty := map[string]silence{}
	s.current.Store(&empty)
	return s
}

func (s *silenceStore) publish(m map[string]silence) {
	if m == nil {
		m = map[string]silence{}
	}
	s.current.Store(&m)
}

func (s *silenceStore) snapshot() map[string]silence {
	if s == nil {
		return nil
	}
	p := s.current.Load()
	if p == nil {
		return nil
	}
	return *p
}

func (s *silenceStore) now() time.Time {
	if s == nil || s.clock == nil {
		return time.Now()
	}
	return s.clock.Now()
}

// active reports target's silence when now is strictly before its end.
func (s *silenceStore) active(target string, now time.Time) (silence, bool) {
	sil, ok := s.snapshot()[target]
	if !ok || !now.Before(sil.EndsAt) {
		return silence{}, false
	}
	return sil, true
}

// list returns the silences active at now, sorted by target. It is never nil.
func (s *silenceStore) list(now time.Time) []silence {
	out := make([]silence, 0)
	for _, sil := range s.snapshot() {
		if now.Before(sil.EndsAt) {
			out = append(out, sil)
		}
	}
	slices.SortFunc(out, func(a, b silence) int { return strings.Compare(a.Target, b.Target) })
	return out
}

// activeCount is the number of silences active at now.
func (s *silenceStore) activeCount(now time.Time) int {
	n := 0
	for _, sil := range s.snapshot() {
		if now.Before(sil.EndsAt) {
			n++
		}
	}
	return n
}

// set stores sil, replacing any active silence for its target. Expired
// entries are dropped. The file is replaced before the new map is published;
// a failed write leaves the previous map in place. replaced reports whether
// an active silence was overwritten.
func (s *silenceStore) set(sil silence) (bool, error) {
	if s == nil {
		return false, errors.New("no silence store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, _ := s.cloneActive(s.now())
	_, replaced := next[sil.Target]
	next[sil.Target] = sil
	if err := s.persist(next); err != nil {
		return false, err
	}
	s.publish(next)
	return replaced, nil
}

// remove ends target's active silence and drops expired entries. It reports
// whether an active silence was removed. When nothing would change, the file
// is left untouched. A failed write leaves the published map unchanged.
func (s *silenceStore) remove(target string) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cur, exists := s.snapshot()[target]
	active := exists && now.Before(cur.EndsAt)
	next, dropped := s.cloneActive(now)
	delete(next, target)
	if !active && !dropped {
		return false, nil
	}
	if err := s.persist(next); err != nil {
		return false, err
	}
	s.publish(next)
	return active, nil
}

// cloneActive copies entries still active at now. dropped reports whether the
// published map held an entry that has ended.
func (s *silenceStore) cloneActive(now time.Time) (map[string]silence, bool) {
	next := map[string]silence{}
	dropped := false
	for name, sil := range s.snapshot() {
		if !now.Before(sil.EndsAt) {
			dropped = true
			continue
		}
		next[name] = sil
	}
	return next, dropped
}

func (s *silenceStore) persist(m map[string]silence) error {
	list := make([]silence, 0, len(m))
	for _, sil := range m {
		list = append(list, sil)
	}
	slices.SortFunc(list, func(a, b silence) int { return strings.Compare(a.Target, b.Target) })
	return writeJSONAtomic(s.dir, silencesFileName, list)
}

// validateSilence checks a silence request against the listed monitor names.
// It returns one "field: message" error for each failing field. On success
// the silence carries the trimmed reason and second-precision UTC times;
// CreatedBy is left empty for the caller to fill.
func validateSilence(req silenceRequest, targets []string, now time.Time) (silence, []string) {
	var errs []string
	if !slices.Contains(targets, req.Target) {
		errs = append(errs, "target: no monitor named "+strconv.Quote(req.Target))
	}
	reason := strings.TrimSpace(req.Reason)
	if why := reasonProblem(req.Reason); why != "" {
		errs = append(errs, "reason: "+why)
	}
	end, endErrs := silenceEnd(req, now)
	errs = append(errs, endErrs...)
	if len(errs) > 0 {
		return silence{}, errs
	}
	return silence{
		Target: req.Target, Reason: reason, CreatedBy: "",
		CreatedAt: silenceTime(now), EndsAt: end,
	}, nil
}

func reasonProblem(reason string) string {
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return "reason is required"
	case utf8.RuneCountInString(reason) > maxSilenceReason:
		return "reason must be at most 200 characters"
	case hasControlRune(reason):
		return "reason must not contain control characters"
	default:
		return ""
	}
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// silenceEnd resolves the single end field. Neither field and both fields
// are errors; a present ends_at is reported on its own field.
func silenceEnd(req silenceRequest, now time.Time) (time.Time, []string) {
	duration := strings.TrimSpace(req.Duration)
	endsAt := strings.TrimSpace(req.EndsAt)
	hasDur := duration != ""
	hasEnd := endsAt != ""
	if hasDur == hasEnd {
		errs := []string{"duration: give exactly one of duration and ends_at"}
		if hasEnd {
			errs = append(errs, "ends_at: give exactly one of duration and ends_at")
		}
		return time.Time{}, errs
	}
	if hasDur {
		d, err := time.ParseDuration(duration)
		if err != nil {
			return time.Time{}, []string{"duration: invalid duration " + strconv.Quote(duration)}
		}
		end := silenceTime(now.Add(d))
		if msg := endLimit("duration", end, now); msg != "" {
			return time.Time{}, []string{msg}
		}
		return end, nil
	}
	parsed, err := time.Parse(time.RFC3339, endsAt)
	if err != nil {
		return time.Time{}, []string{"ends_at: must be RFC 3339"}
	}
	end := silenceTime(parsed)
	if msg := endLimit("ends_at", end, now); msg != "" {
		return time.Time{}, []string{msg}
	}
	return end, nil
}

func endLimit(field string, end, now time.Time) string {
	if !end.After(now) {
		return field + ": the silence must end in the future"
	}
	if end.After(now.Add(maxSilence)) {
		return field + ": a silence may last at most 24 hours"
	}
	return ""
}

func silenceTime(t time.Time) time.Time {
	return t.UTC().Truncate(time.Second)
}

func storedReasonProblem(reason string) string {
	if strings.TrimSpace(reason) != reason {
		return "reason is not trimmed"
	}
	return reasonProblem(reason)
}

// validStoredSilence reports why a file entry cannot be applied, or "" when
// it is well formed. Expiry and membership of the monitor list are separate
// checks.
func validStoredSilence(s silence, now time.Time) string {
	if s.Target == "" {
		return "target is empty"
	}
	if why := storedReasonProblem(s.Reason); why != "" {
		return why
	}
	if hasControlRune(s.CreatedBy) {
		return "created_by contains a control character"
	}
	if s.CreatedAt.IsZero() || s.EndsAt.IsZero() {
		return "missing time"
	}
	if !s.EndsAt.After(s.CreatedAt) {
		return "ends_at is not after created_at"
	}
	if s.EndsAt.After(s.CreatedAt.Add(maxSilence)) {
		return "ends_at is more than 24 hours after created_at"
	}
	if s.EndsAt.After(now.Add(maxSilence)) {
		return "ends_at is more than 24 hours from now"
	}
	return ""
}

// loadSilences reads silences.json from dir. A missing file is an empty store.
// A file that cannot be decoded is logged at error, naming the file, and
// yields an empty store so startup can continue. An entry that cannot be
// decoded, has expired, names no target in names, or fails validation is
// skipped with a warning and left in the file until the next write.
func loadSilences(dir string, names map[string]bool, clock tstime.Clock, log *slog.Logger) *silenceStore {
	s := newSilenceStore(dir, clock, log)
	s.readFile(names, s.now())
	return s
}

func (s *silenceStore) readFile(names map[string]bool, now time.Time) {
	path := filepath.Join(s.dir, silencesFileName)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		s.log.Error("cannot read "+silencesFileName, "file", path, "err", err)
		return
	}
	var raws []json.RawMessage
	if decErr := json.Unmarshal(b, &raws); decErr != nil {
		s.log.Error("cannot read "+silencesFileName, "file", path, "err", decErr)
		return
	}
	kept := map[string]silence{}
	for _, raw := range raws {
		var e silence
		if decErr := json.Unmarshal(raw, &e); decErr != nil {
			target := ""
			var named struct {
				Target string `json:"target"`
			}
			if json.Unmarshal(raw, &named) == nil {
				target = named.Target
			}
			s.log.Warn("skipping silence in "+silencesFileName,
				"target", target, "reason", "cannot decode: "+decErr.Error())
			continue
		}
		switch {
		case !now.Before(e.EndsAt):
			s.log.Warn("skipping silence in "+silencesFileName, "target", e.Target, "reason", "expired")
		case !names[e.Target]:
			s.log.Warn("skipping silence in "+silencesFileName,
				"target", e.Target, "reason", "target is not a listed monitor")
		default:
			if why := validStoredSilence(e, now); why != "" {
				s.log.Warn("skipping silence in "+silencesFileName, "target", e.Target, "reason", why)
				continue
			}
			kept[e.Target] = e
		}
	}
	s.publish(kept)
}
