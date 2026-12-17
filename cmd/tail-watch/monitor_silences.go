package main

import (
	"encoding/json"
	"net/http"
	"strconv"
)

func (m *monitorManager) handleListSilences(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.silences.list(m.clock.Now()))
}

func (m *monitorManager) handleCreateSilence(w http.ResponseWriter, r *http.Request) {
	req, aerr := decodeSilence(w, r)
	if aerr != nil {
		writeAPIError(w, aerr)
		return
	}
	setAuditName(w, req.Target)
	sil, replaced, aerr := m.commitSilence(r, req)
	if aerr != nil {
		writeAPIError(w, aerr)
		return
	}
	status := http.StatusCreated
	if replaced {
		status = http.StatusOK
	}
	writeJSON(w, status, sil)
}

func (m *monitorManager) handleDeleteSilence(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	setAuditName(w, name)
	removed, err := m.silences.remove(name)
	if err != nil {
		m.log.ErrorContext(r.Context(), "persist silence", "target", name, "err", err)
		writeAPIError(w, fail(http.StatusInternalServerError, "cannot save "+silencesFileName+": "+err.Error()))
		return
	}
	if !removed {
		writeAPIError(w, fail(http.StatusNotFound, "no active silence for "+strconv.Quote(name)))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeSilence(w http.ResponseWriter, r *http.Request) (silenceRequest, *apiError) {
	var req silenceRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMonitorBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fail(http.StatusBadRequest, "invalid JSON body: "+err.Error())
	}
	return req, nil
}

// commitSilence resolves created_by before the manager mutex, because that
// lookup calls tailscaled. Validation and the store write then share the
// mutex, so a concurrent target delete cannot drop the monitor between them.
// The store mutex is taken only while the manager mutex is held.
func (m *monitorManager) commitSilence(r *http.Request, req silenceRequest) (silence, bool, *apiError) {
	author := m.silenceAuthor(r)
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.targets()))
	for _, t := range m.targets() {
		names = append(names, t.Name)
	}
	sil, errs := validateSilence(req, names, m.clock.Now())
	if len(errs) > 0 {
		return silence{}, false, fail(http.StatusUnprocessableEntity, errs...)
	}
	sil.CreatedBy = author
	replaced, err := m.silences.set(sil)
	if err != nil {
		m.log.ErrorContext(r.Context(), "persist silence", "err", err)
		msg := "cannot save " + silencesFileName + ": " + err.Error()
		return silence{}, false, fail(http.StatusInternalServerError, msg)
	}
	return sil, replaced, nil
}

// silenceAuthor is the login WhoIs reports, otherwise the node name. An
// unresolved caller, or a manager with no resolver, stores an empty created_by.
func (m *monitorManager) silenceAuthor(r *http.Request) string {
	if m == nil || m.authz == nil {
		return ""
	}
	c, err := m.authz.resolve(r)
	if err != nil {
		return ""
	}
	if c.User != "" {
		return c.User
	}
	return c.Node
}
