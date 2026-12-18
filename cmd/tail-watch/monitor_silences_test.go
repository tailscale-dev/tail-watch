package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func silenceWhen() time.Time {
	return time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
}

func pinSilenceClock(e *apiEnv, start time.Time) {
	clk := testClock(start)
	e.mgr.clock = clk
	e.mgr.silences.clock = clk
}

func postSilence(t *testing.T, e *apiEnv, body string, opts ...reqOpt) (int, string) {
	t.Helper()
	return e.do(t, http.MethodPost, "/api/v1/silences", body, opts...)
}

func decodeSilenceBody(t *testing.T, body string) silence {
	t.Helper()
	var sil silence
	if err := json.Unmarshal([]byte(body), &sil); err != nil {
		t.Fatalf("decode silence: %v body %s", err, body)
	}
	return sil
}

func TestSilenceAPIListCreateReplaceDelete(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	assertEmptySilenceList(t, e)
	assertSilenceCreatedOverHTTP(t, e)
	assertSilenceReplacedOverHTTP(t, e)
	assertSilenceListOrder(t, e)
	assertSilenceDeletedOverHTTP(t, e)
	assertSilenceAudit(t, e)
}

func assertEmptySilenceList(t *testing.T, e *apiEnv) {
	t.Helper()
	status, body := e.do(t, http.MethodGet, "/api/v1/silences", "")
	if status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty list %d %s", status, body)
	}
}

func assertSilenceCreatedOverHTTP(t *testing.T, e *apiEnv) {
	t.Helper()
	const nas = `{"target":"nyc-nas","reason":"kernel upgrade","duration":"2h"}`
	status, body := postSilence(t, e, nas)
	if status != http.StatusCreated {
		t.Fatalf("create %d %s", status, body)
	}
	got := decodeSilenceBody(t, body)
	if got.Target != "nyc-nas" || got.Reason != "kernel upgrade" || got.CreatedBy != "" {
		t.Fatalf("created %+v", got)
	}
	if !got.CreatedAt.Equal(silenceWhen()) || !got.EndsAt.Equal(silenceWhen().Add(2*time.Hour)) {
		t.Fatalf("window created %s ends %s", got.CreatedAt, got.EndsAt)
	}
}

func assertSilenceReplacedOverHTTP(t *testing.T, e *apiEnv) {
	t.Helper()
	status, body := postSilence(t, e, `{"target":"nyc-nas","reason":"still upgrading","duration":"4h"}`)
	if status != http.StatusOK {
		t.Fatalf("replace %d %s", status, body)
	}
	got := decodeSilenceBody(t, body)
	if got.Reason != "still upgrading" || !got.EndsAt.Equal(silenceWhen().Add(4*time.Hour)) {
		t.Fatalf("replaced %+v", got)
	}
}

func assertSilenceListOrder(t *testing.T, e *apiEnv) {
	t.Helper()
	status, body := postSilence(t, e, `{"target":"nyc-router","reason":"firmware","duration":"1h"}`)
	if status != http.StatusCreated {
		t.Fatalf("second create %d %s", status, body)
	}
	status, body = e.do(t, http.MethodGet, "/api/v1/silences", "")
	if status != http.StatusOK {
		t.Fatalf("list %d %s", status, body)
	}
	var listed []silence
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].Target != "nyc-nas" || listed[1].Target != "nyc-router" {
		t.Fatalf("list order %+v", listed)
	}
}

func assertSilenceDeletedOverHTTP(t *testing.T, e *apiEnv) {
	t.Helper()
	status, body := e.do(t, http.MethodDelete, "/api/v1/silences/nyc-router", "")
	if status != http.StatusNoContent || body != "" {
		t.Fatalf("delete %d %q", status, body)
	}
	status, body = e.do(t, http.MethodDelete, "/api/v1/silences/nyc-router", "")
	if status != http.StatusNotFound || !strings.Contains(body, "nyc-router") {
		t.Fatalf("delete missing %d %s", status, body)
	}
	status, body = e.do(t, http.MethodGet, "/api/v1/silences", "")
	var listed []silence
	if err := json.Unmarshal([]byte(body), &listed); err != nil || len(listed) != 1 || listed[0].Target != "nyc-nas" {
		t.Fatalf("after delete %d %s", status, body)
	}
}

func assertSilenceAudit(t *testing.T, e *apiEnv) {
	t.Helper()
	out := e.logs.String()
	for _, want := range []string{
		"silence write", `"op":"silence.create"`, `"target":"nyc-nas"`, `"outcome":"accepted"`,
		`"op":"silence.delete"`, `"target":"nyc-router"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("audit log missing %s:\n%s", want, out)
		}
	}
}

func TestSilenceAPIValidation(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 201)
	cases := []struct {
		name string
		body string
		want int
		msg  string
	}{
		{
			name: "exactly 24h",
			body: `{"target":"nyc-nas","reason":"upgrade","duration":"24h"}`,
			want: http.StatusCreated, msg: "",
		},
		{
			name: "exactly 24h ends_at",
			body: `{"target":"nyc-router","reason":"upgrade","ends_at":"2026-04-03T10:00:00Z"}`,
			want: http.StatusCreated, msg: "",
		},
		{
			name: "24h1s",
			body: `{"target":"nyc-nas","reason":"upgrade","duration":"24h1s"}`,
			want: http.StatusUnprocessableEntity, msg: "at most 24 hours",
		},
		{
			name: "25h",
			body: `{"target":"nyc-nas","reason":"upgrade","duration":"25h"}`,
			want: http.StatusUnprocessableEntity, msg: "at most 24 hours",
		},
		{
			name: "ends_at too far",
			body: `{"target":"nyc-nas","reason":"upgrade","ends_at":"2026-04-03T10:00:01Z"}`,
			want: http.StatusUnprocessableEntity, msg: "at most 24 hours",
		},
		{
			name: "ends_at in the past",
			body: `{"target":"nyc-nas","reason":"upgrade","ends_at":"2026-04-02T09:00:00Z"}`,
			want: http.StatusUnprocessableEntity, msg: "the silence must end in the future",
		},
		{
			name: "both fields",
			body: `{"target":"nyc-nas","reason":"upgrade","duration":"1h","ends_at":"2026-04-02T11:00:00Z"}`,
			want: http.StatusUnprocessableEntity, msg: "give exactly one of duration and ends_at",
		},
		{
			name: "neither field",
			body: `{"target":"nyc-nas","reason":"upgrade"}`,
			want: http.StatusUnprocessableEntity, msg: "duration: give exactly one of duration and ends_at",
		},
		{
			name: "unknown target",
			body: `{"target":"ghost","reason":"upgrade","duration":"1h"}`,
			want: http.StatusUnprocessableEntity, msg: `no monitor named \"ghost\"`,
		},
		{
			name: "blank reason",
			body: `{"target":"nyc-nas","reason":"  ","duration":"1h"}`,
			want: http.StatusUnprocessableEntity, msg: "reason is required",
		},
		{
			name: "reason too long",
			body: `{"target":"nyc-nas","reason":"` + long + `","duration":"1h"}`,
			want: http.StatusUnprocessableEntity, msg: "reason must be at most 200 characters",
		},
		{
			name: "control character",
			body: `{"target":"nyc-nas","reason":"bad\nreason","duration":"1h"}`,
			want: http.StatusUnprocessableEntity, msg: "reason must not contain control characters",
		},
		{
			name: "created_by in the body",
			body: `{"target":"nyc-nas","reason":"upgrade","duration":"1h","created_by":"eve"}`,
			want: http.StatusBadRequest, msg: "created_by",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newAPIEnv(t)
			pinSilenceClock(env, silenceWhen())
			status, body := postSilence(t, env, tt.body)
			if status != tt.want || (tt.msg != "" && !strings.Contains(body, tt.msg)) {
				t.Fatalf("%d %s", status, body)
			}
			if tt.name == "unknown target" {
				if _, ok := env.mgr.silences.active("ghost", silenceWhen()); ok {
					t.Fatal("unknown target was stored")
				}
			}
		})
	}
}

func TestSilenceAPIGuard(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	const body = `{"target":"nyc-nas","reason":"kernel upgrade","duration":"2h"}`

	if s, b := postSilence(t, e, body, withHeader("Content-Type", "text/plain")); s != http.StatusUnsupportedMediaType {
		t.Fatalf("content type %d %s", s, b)
	}
	if s, b := e.do(t, http.MethodDelete, "/api/v1/silences/nyc-nas", "",
		withHeader("Content-Type", "text/plain")); s != http.StatusUnsupportedMediaType {
		t.Fatalf("delete content type %d %s", s, b)
	}
	if s, b := postSilence(t, e, body, withHeader("Origin", "https://example.com")); s != http.StatusForbidden ||
		!strings.Contains(b, "cross-origin") {
		t.Fatalf("origin %d %s", s, b)
	}
	if e.mgr.silences.activeCount(silenceWhen()) != 0 {
		t.Fatal("a refused write stored a silence")
	}

	if s, b := postSilence(t, e, body); s != http.StatusCreated {
		t.Fatalf("create %d %s", s, b)
	}
	if s, b := e.do(t, http.MethodDelete, "/api/v1/silences/nyc-nas", "",
		withHeader("Origin", "https://example.com")); s != http.StatusForbidden {
		t.Fatalf("delete origin %d %s", s, b)
	}
	if _, ok := e.mgr.silences.active("nyc-nas", silenceWhen()); !ok {
		t.Fatal("foreign Origin removed the silence")
	}

	e.logs.Reset()
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.mgr.silences.dir = blocker
	if s, b := postSilence(t, e, `{"target":"nyc-router","reason":"firmware","duration":"1h"}`); s !=
		http.StatusInternalServerError || !strings.Contains(b, silencesFileName) {
		t.Fatalf("write failure %d %s", s, b)
	}
	if _, ok := e.mgr.silences.active("nyc-router", silenceWhen()); ok {
		t.Fatal("failed write published a silence")
	}
	out := e.logs.String()
	for _, want := range []string{`"op":"silence.create"`, `"target":"nyc-router"`, `"outcome":"refused"`} {
		if !strings.Contains(out, want) {
			t.Errorf("audit log missing %s:\n%s", want, out)
		}
	}
}

func TestSilenceAPIRoles(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	const body = `{"target":"nyc-nas","reason":"kernel upgrade","duration":"2h"}`
	xff := withHeader("X-Forwarded-For", "100.64.0.7")

	if s, b := postSilence(t, e, body); s != http.StatusCreated {
		t.Fatalf("seed %d %s", s, b)
	}
	e.useIdentity(whoisCaller("alice@example.com", "phone", nil, `{"role":"viewer"}`))
	s, b := e.do(t, http.MethodGet, "/api/v1/silences", "", xff)
	if s != http.StatusOK || !strings.Contains(b, "nyc-nas") {
		t.Fatalf("viewer list %d %s", s, b)
	}
	s, b = postSilence(t, e, body, xff)
	if s != http.StatusForbidden || !strings.Contains(b, "role editor is required") {
		t.Fatalf("viewer create %d %s", s, b)
	}
	s, b = e.do(t, http.MethodDelete, "/api/v1/silences/nyc-nas", "", xff)
	if s != http.StatusForbidden {
		t.Fatalf("viewer delete %d %s", s, b)
	}
	if _, ok := e.mgr.silences.active("nyc-nas", silenceWhen()); !ok {
		t.Fatal("viewer removed the silence")
	}

	editor := newAPIEnv(t)
	pinSilenceClock(editor, silenceWhen())
	editor.useIdentity(whoisCaller("alice@example.com", "phone", nil, `{"role":"editor"}`))
	editor.logs.Reset()
	status, got := postSilence(t, editor, body, xff)
	if status != http.StatusCreated {
		t.Fatalf("editor create %d %s", status, got)
	}
	if by := decodeSilenceBody(t, got).CreatedBy; by != "alice@example.com" {
		t.Fatalf("created_by %q", by)
	}
	audit := editor.logs.String()
	for _, want := range []string{
		"silence write", `"op":"silence.create"`, `"target":"nyc-nas"`, `"outcome":"accepted"`,
		`"user":"alice@example.com"`, `"node":"phone"`, `"role":"editor"`,
	} {
		if !strings.Contains(audit, want) {
			t.Errorf("audit log missing %s:\n%s", want, audit)
		}
	}

	tagged := newAPIEnv(t)
	pinSilenceClock(tagged, silenceWhen())
	tagged.useIdentity(whoisCaller("ignored@example.com", "db", []string{"tag:db"}, `{"role":"editor"}`))
	status, got = postSilence(t, tagged, body, xff)
	if status != http.StatusCreated {
		t.Fatalf("tagged create %d %s", status, got)
	}
	if by := decodeSilenceBody(t, got).CreatedBy; by != "db" {
		t.Fatalf("tagged created_by %q", by)
	}

	off := newAPIEnv(t)
	pinSilenceClock(off, silenceWhen())
	off.mgr.authz = roleResolver(ident(nil, errors.New("whois down")), "", false)
	status, got = postSilence(t, off, body, xff)
	if status != http.StatusCreated {
		t.Fatalf("unresolved create %d %s", status, got)
	}
	if by := decodeSilenceBody(t, got).CreatedBy; by != "" {
		t.Fatalf("unresolved created_by %q", by)
	}
}

func TestSilenceOnMonitorRow(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	failN(e.al, alertTarget("nyc-nas", "icmp"), "icmp", layerLAN, 3)
	status, body := postSilence(t, e, `{"target":"nyc-nas","reason":"kernel upgrade","duration":"2h"}`)
	if status != http.StatusCreated {
		t.Fatalf("create %d %s", status, body)
	}
	status, body = e.do(t, http.MethodGet, "/api/v1/targets", "")
	if status != http.StatusOK {
		t.Fatalf("list %d %s", status, body)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatal(err)
	}
	byName := map[string]map[string]json.RawMessage{}
	for _, row := range rows {
		var name string
		if err := json.Unmarshal(row["name"], &name); err != nil {
			t.Fatal(err)
		}
		byName[name] = row
	}
	raw, ok := byName["nyc-nas"]["silence"]
	if !ok {
		t.Fatal("silenced row omitted silence")
	}
	sil := decodeSilenceBody(t, string(raw))
	if sil.Reason != "kernel upgrade" || sil.Target != "nyc-nas" {
		t.Fatalf("row silence %+v", sil)
	}
	var state string
	if err := json.Unmarshal(byName["nyc-nas"]["state"], &state); err != nil || state != "DOWN" {
		t.Fatalf("silenced target state %q err %v", state, err)
	}
	if _, present := byName["nyc-router"]["silence"]; present {
		t.Fatalf("unsilenced row carried silence: %s", byName["nyc-router"]["silence"])
	}
}

func TestSilenceFollowsMonitorDeleteAndEdit(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	if s, b := e.do(t, http.MethodPost, "/api/v1/targets", labNAS); s != http.StatusCreated {
		t.Fatalf("create monitor %d %s", s, b)
	}
	if s, b := postSilence(t, e, `{"target":"lab-nas","reason":"disk swap","duration":"2h"}`); s != http.StatusCreated {
		t.Fatalf("silence %d %s", s, b)
	}
	edited := `{"name":"lab-nas","addr":"10.9.0.1","checks":["icmp"],"interval":"30s","timeout":"3s"}`
	if s, b := e.do(t, http.MethodPut, "/api/v1/targets/lab-nas", edited); s != http.StatusOK {
		t.Fatalf("edit %d %s", s, b)
	}
	if row := e.list(t)["lab-nas"]; row.Silence == nil || row.Silence.Reason != "disk swap" {
		t.Fatalf("edit dropped the silence: %+v", row.Silence)
	}
	if s, b := e.do(t, http.MethodDelete, "/api/v1/targets/lab-nas", ""); s != http.StatusNoContent {
		t.Fatalf("delete monitor %d %s", s, b)
	}
	if _, ok := e.mgr.silences.active("lab-nas", silenceWhen()); ok {
		t.Fatal("deleted monitor stayed silenced")
	}
	if s, b := e.do(t, http.MethodPost, "/api/v1/targets", labNAS); s != http.StatusCreated {
		t.Fatalf("recreate %d %s", s, b)
	}
	if row := e.list(t)["lab-nas"]; row.Silence != nil {
		t.Fatalf("recreated monitor was silenced: %+v", row.Silence)
	}
}

func TestMonitorDeleteLogsSilenceWriteFailure(t *testing.T) {
	t.Parallel()
	e := newAPIEnv(t)
	pinSilenceClock(e, silenceWhen())
	if s, b := e.do(t, http.MethodPost, "/api/v1/targets", labNAS); s != http.StatusCreated {
		t.Fatalf("create monitor %d %s", s, b)
	}
	if s, b := postSilence(t, e, `{"target":"lab-nas","reason":"disk swap","duration":"2h"}`); s != http.StatusCreated {
		t.Fatalf("silence %d %s", s, b)
	}
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.mgr.silences.dir = blocker
	e.logs.Reset()
	if s, b := e.do(t, http.MethodDelete, "/api/v1/targets/lab-nas", ""); s != http.StatusNoContent {
		t.Fatalf("delete %d %s", s, b)
	}
	if !strings.Contains(e.logs.String(), "cannot remove silence for deleted monitor") {
		t.Fatalf("write error was not logged:\n%s", e.logs.String())
	}
	if _, ok := e.mgr.silences.active("lab-nas", silenceWhen()); !ok {
		t.Fatal("failed silence rewrite cleared the published silence")
	}
}

func TestSilencesHiddenWhenUIOff(t *testing.T) {
	t.Parallel()
	a := new(app)
	mux := http.NewServeMux()
	a.mountMonitorUI(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/api/v1/silences")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ui off %d %s", resp.StatusCode, b)
	}
}
