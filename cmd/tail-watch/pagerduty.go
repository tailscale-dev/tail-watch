package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	pdActionTrigger = "trigger"
	pdActionResolve = "resolve"

	pdSeverityCritical = "critical"
	pdSeverityWarning  = "warning"
	pdSeverityInfo     = "info"

	pdMaxSummary   = 1024
	pdMaxDedup     = 255
	pdDedupHashHex = 16
	pdMaxErrorLen  = 300

	pdTestPrefix          = "tail-watch-test/"
	pdCollectorPrefix     = "tail-watch-collector:"
	pdComponentTailscaled = "tailscaled"
	pdDefaultSource       = "tail-watch"
	pdLinkText            = "tail-watch monitor"
	pdEllipsis            = "…"

	pdEndpointUS = "https://events.pagerduty.com/v2/enqueue"
	pdEndpointEU = "https://events.eu.pagerduty.com/v2/enqueue"
)

// pagerDutySink posts one Events API v2 request per event. The routing key is
// read in Send and is never part of a rendered body.
type pagerDutySink struct {
	cfg    SinkConfig
	col    CollectorInfo
	client *http.Client
	// endpoint is the Events API URL. Tests replace it with an httptest.Server.
	endpoint string
}

func newPagerDutySink(cfg SinkConfig, col CollectorInfo, client *http.Client) *pagerDutySink {
	return &pagerDutySink{cfg: cfg, col: col, client: client, endpoint: pagerDutyEndpoint(cfg.Region)}
}

func pagerDutyEndpoint(region string) string {
	endpoints := map[string]string{
		pagerDutyRegionUS: pdEndpointUS,
		pagerDutyRegionEU: pdEndpointEU,
	}
	if u, ok := endpoints[region]; ok {
		return u
	}
	return pdEndpointUS
}

func (s *pagerDutySink) Name() string { return s.cfg.Name }

func (s *pagerDutySink) MinInterval() time.Duration { return 0 }

type pdRequest struct {
	RoutingKey  string     `json:"routing_key,omitempty"`
	EventAction string     `json:"event_action"`
	DedupKey    string     `json:"dedup_key"`
	Payload     *pdPayload `json:"payload,omitempty"`
	Links       []pdLink   `json:"links,omitempty"`
}

type pdPayload struct {
	Summary       string    `json:"summary"`
	Source        string    `json:"source"`
	Severity      string    `json:"severity"`
	Timestamp     string    `json:"timestamp"`
	Component     string    `json:"component,omitempty"`
	Group         string    `json:"group,omitempty"`
	Class         string    `json:"class,omitempty"`
	CustomDetails pdDetails `json:"custom_details"`
}

type pdDetails struct {
	Address    string        `json:"address,omitempty"`
	Site       string        `json:"site,omitempty"`
	Parent     string        `json:"parent,omitempty"`
	Path       *pdPath       `json:"path,omitempty"`
	Error      string        `json:"error,omitempty"`
	Since      string        `json:"since,omitempty"`
	Failures   int           `json:"failures,omitempty"`
	Dependents []string      `json:"dependents,omitempty"`
	EventID    string        `json:"event_id,omitempty"`
	Collector  string        `json:"collector,omitempty"`
	Implicit   bool          `json:"implicit,omitempty"`
	Tailscaled *pdTailscaled `json:"tailscaled,omitempty"`
}

type pdTailscaled struct {
	State    string   `json:"state"`
	Warnings []string `json:"warnings"`
}

type pdPath struct {
	Kind      string `json:"kind,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	LatencyMS *int64 `json:"latency_ms,omitempty"`
}

type pdLink struct {
	Href string `json:"href"`
	Text string `json:"text"`
}

// Render builds one Events API body. routing_key is left empty so a queued
// body does not hold the integration key. mentionRenderer is not implemented.
func (s *pagerDutySink) Render(evs []Event, _ string) ([]byte, error) {
	if len(evs) != 1 {
		return nil, fmt.Errorf("pagerduty sink %s: %d events in a single-event request", s.cfg.Name, len(evs))
	}
	req, err := s.pdRequest(evs[0])
	if err != nil {
		return nil, err
	}
	return marshalJSON(req)
}

func (s *pagerDutySink) pdRequest(ev Event) (pdRequest, error) {
	switch ev.Type {
	case EventDown:
		return s.triggerRequest(ev), nil
	case EventRecovered:
		return resolveRequest(ev), nil
	case EventImpaired:
		return s.collectorTrigger(ev), nil
	case EventCollectorRecovered:
		return collectorResolve(ev), nil
	case EventTest:
		return s.testRequest(ev), nil
	case EventFlapping, EventDegraded, EventStarted:
		return unsupportedPagerDutyEvent(s.cfg.Name, ev.Type)
	default:
		return unsupportedPagerDutyEvent(s.cfg.Name, ev.Type)
	}
}

func unsupportedPagerDutyEvent(name string, typ EventType) (pdRequest, error) {
	return pdRequest{}, fmt.Errorf("pagerduty sink %s: %s is not a pagerduty event", name, typ)
}

func (s *pagerDutySink) triggerRequest(ev Event) pdRequest {
	return pdRequest{
		RoutingKey:  "",
		EventAction: pdActionTrigger,
		DedupKey:    pagerDutyDedupKey(eventTargetName(ev), ev.Check),
		Payload:     s.downPayload(ev),
		Links:       s.links(ev),
	}
}

func resolveRequest(ev Event) pdRequest {
	return pdRequest{
		RoutingKey:  "",
		EventAction: pdActionResolve,
		DedupKey:    pagerDutyDedupKey(eventTargetName(ev), ev.Check),
		Payload:     nil,
		Links:       nil,
	}
}

func (s *pagerDutySink) testRequest(ev Event) pdRequest {
	name := pagerDutyCollectorName(s.col.Name)
	return pdRequest{
		RoutingKey:  "",
		EventAction: pdActionTrigger,
		DedupKey:    pdTestPrefix + name,
		Payload: &pdPayload{
			Summary:       "tail-watch test notification from " + name,
			Source:        name,
			Severity:      pdSeverityInfo,
			Timestamp:     pagerDutyTime(ev.Time),
			Component:     "",
			Group:         "",
			Class:         "",
			CustomDetails: testDetails(ev, name),
		},
		Links: nil,
	}
}

func (s *pagerDutySink) downPayload(ev Event) *pdPayload {
	return &pdPayload{
		Summary:       pagerDutySummary(ev),
		Source:        eventTargetName(ev),
		Severity:      pagerDutySeverity(ev.Severity),
		Timestamp:     pagerDutyTime(ev.Time),
		Component:     ev.Check,
		Group:         eventSite(ev),
		Class:         ev.Layer,
		CustomDetails: pagerDutyDetails(ev),
	}
}

func pagerDutySummary(ev Event) string {
	var b strings.Builder
	b.WriteString(eventTargetName(ev))
	b.WriteByte(' ')
	b.WriteString(ev.Check)
	b.WriteString(" DOWN")
	if ev.Layer != "" {
		b.WriteString(" (")
		b.WriteString(ev.Layer)
		b.WriteByte(')')
	}
	if ev.Error != "" {
		b.WriteString(": ")
		b.WriteString(ev.Error)
	}
	return cutSummary(b.String())
}

func cutSummary(s string) string {
	if len(s) <= pdMaxSummary {
		return s
	}
	return truncate(s, pdMaxSummary-len(pdEllipsis))
}

func pagerDutySeverity(sev Severity) string {
	switch sev {
	case SeverityPage:
		return pdSeverityCritical
	case SeverityWarn:
		return pdSeverityWarning
	case SeverityInfo:
		return pdSeverityInfo
	default:
		return pdSeverityInfo
	}
}

func pagerDutyDetails(ev Event) pdDetails {
	d := pdDetails{
		Address: "", Site: "", Parent: "", Path: nil, Error: "", Since: "",
		Failures: ev.Failures, Dependents: nil, EventID: ev.ID, Collector: ev.Collector.Name, Implicit: false,
		Tailscaled: nil,
	}
	if ev.Target != nil {
		d.Address = ev.Target.Addr
		d.Site = ev.Target.Site
		d.Parent = ev.Target.Parent
		d.Implicit = ev.Target.Implicit
	}
	if ev.Error != "" {
		d.Error = truncate(ev.Error, pdMaxErrorLen)
	}
	if ev.Since != nil {
		d.Since = pagerDutyTime(*ev.Since)
	}
	if ev.Path != nil {
		d.Path = pagerDutyPath(ev.Path)
	}
	if ev.Dependents != nil && len(*ev.Dependents) > 0 {
		d.Dependents = *ev.Dependents
	}
	return d
}

func testDetails(ev Event, collector string) pdDetails {
	return pdDetails{
		Address: "", Site: "", Parent: "", Path: nil, Error: "", Since: "",
		Failures: 0, Dependents: nil, EventID: ev.ID, Collector: collector, Implicit: false, Tailscaled: nil,
	}
}

func pagerDutyPath(p *EventPath) *pdPath {
	if p.Kind == "" && p.Endpoint == "" && p.LatencyMS == nil {
		return nil
	}
	return &pdPath{Kind: p.Kind, Endpoint: p.Endpoint, LatencyMS: p.LatencyMS}
}

func (s *pagerDutySink) collectorTrigger(ev Event) pdRequest {
	name := pagerDutyCollectorName(ev.Collector.Name)
	return pdRequest{
		RoutingKey:  "",
		EventAction: pdActionTrigger,
		DedupKey:    pagerDutyCollectorDedupKey(name),
		Payload:     collectorPayload(ev, name),
		Links:       s.collectorLinks(),
	}
}

func collectorResolve(ev Event) pdRequest {
	name := pagerDutyCollectorName(ev.Collector.Name)
	return pdRequest{
		RoutingKey:  "",
		EventAction: pdActionResolve,
		DedupKey:    pagerDutyCollectorDedupKey(name),
		Payload:     nil,
		Links:       nil,
	}
}

func collectorPayload(ev Event, name string) *pdPayload {
	details := pagerDutyDetails(ev)
	details.Tailscaled = pagerDutyTailscaled(ev)
	return &pdPayload{
		Summary:       cutSummary(name + ": " + ev.Error),
		Source:        name,
		Severity:      pagerDutySeverity(ev.Severity),
		Timestamp:     pagerDutyTime(ev.Time),
		Component:     pdComponentTailscaled,
		Group:         "",
		Class:         "",
		CustomDetails: details,
	}
}

func pagerDutyTailscaled(ev Event) *pdTailscaled {
	if ev.Tailscaled == nil {
		return &pdTailscaled{State: "", Warnings: []string{}}
	}
	warnings := ev.Tailscaled.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return &pdTailscaled{State: ev.Tailscaled.State, Warnings: warnings}
}

func (s *pagerDutySink) collectorLinks() []pdLink {
	if s.cfg.StatusURL == "" {
		return nil
	}
	return []pdLink{{
		Href: strings.TrimRight(s.cfg.StatusURL, "/"),
		Text: pdLinkText,
	}}
}

func (s *pagerDutySink) links(ev Event) []pdLink {
	if s.cfg.StatusURL == "" || ev.Target == nil || ev.Target.Name == "" {
		return nil
	}
	return []pdLink{{
		Href: strings.TrimRight(s.cfg.StatusURL, "/") + "/#" + ev.Target.Name,
		Text: pdLinkText,
	}}
}

func pagerDutyCollectorDedupKey(name string) string {
	key := pdCollectorPrefix + name
	if len(key) <= pdMaxDedup {
		return key
	}
	sum := sha256.Sum256([]byte(name))
	return pdCollectorPrefix + hex.EncodeToString(sum[:])[:pdDedupHashHex]
}

func pagerDutyDedupKey(target, check string) string {
	key := target + "/" + check
	if len(key) <= pdMaxDedup {
		return key
	}
	sum := sha256.Sum256([]byte(check))
	if short := target + "/" + hex.EncodeToString(sum[:])[:pdDedupHashHex]; len(short) <= pdMaxDedup {
		return short
	}
	whole := sha256.Sum256([]byte(key))
	return hex.EncodeToString(whole[:])
}

func pagerDutyCollectorName(name string) string {
	if name == "" {
		return pdDefaultSource
	}
	return name
}

func eventTargetName(ev Event) string {
	if ev.Target == nil {
		return ""
	}
	return ev.Target.Name
}

func eventSite(ev Event) string {
	if ev.Target == nil {
		return ""
	}
	return ev.Target.Site
}

func pagerDutyTime(t stamp) string {
	return t.Time().UTC().Format(time.RFC3339)
}

// Send resolves the routing key, adds it to the queued body, and posts it.
// A test trigger is followed by a resolve of the same dedup key.
func (s *pagerDutySink) Send(ctx context.Context, body []byte, m sendMeta) deliveryResult {
	key, err := s.cfg.RoutingKey.resolve()
	if err != nil {
		return secretUnavailable(fmt.Errorf("sink %s: routing key: %w", s.cfg.Name, err))
	}
	var req pdRequest
	if unmarshalErr := json.Unmarshal(body, &req); unmarshalErr != nil {
		return deliveryResult{
			Class: resultPermanent, Status: 0, Reason: failHTTP4xx, RetryAfter: 0,
			Err: fmt.Errorf("sink %s: pagerduty body: %w", s.cfg.Name, unmarshalErr),
		}
	}
	sent, err := marshalJSON(withRoutingKey(req, key))
	if err != nil {
		return deliveryResult{
			Class: resultPermanent, Status: 0, Reason: failHTTP4xx, RetryAfter: 0,
			Err: fmt.Errorf("sink %s: pagerduty body: %w", s.cfg.Name, err),
		}
	}
	res := s.post(ctx, sent, m.At)
	if res.Class != resultOK || req.DedupKey != pdTestPrefix+pagerDutyCollectorName(s.col.Name) {
		return res
	}
	return s.postResolve(ctx, req, key, m.At)
}

func withRoutingKey(req pdRequest, key string) pdRequest {
	req.RoutingKey = key
	return req
}

func (s *pagerDutySink) postResolve(ctx context.Context, req pdRequest, key string, at time.Time) deliveryResult {
	req.EventAction = pdActionResolve
	req.RoutingKey = key
	req.Payload = nil
	req.Links = nil
	body, err := marshalJSON(req)
	if err != nil {
		return deliveryResult{
			Class: resultPermanent, Status: 0, Reason: failHTTP4xx, RetryAfter: 0,
			Err: fmt.Errorf("sink %s: pagerduty body: %w", s.cfg.Name, err),
		}
	}
	res := s.post(ctx, body, at)
	if res.Class == resultOK {
		return res
	}
	res.Err = fmt.Errorf("resolve of %s failed: %s", req.DedupKey, res.String())
	res.Status = 0
	return res
}

func (s *pagerDutySink) post(ctx context.Context, body []byte, at time.Time) deliveryResult {
	headers := map[string]string{
		headerContentType: contentTypeJSON,
		headerUserAgent:   "tail-watch/" + versionString(),
	}
	return httpPost(ctx, s.client, s.endpoint, body, headers, at)
}
