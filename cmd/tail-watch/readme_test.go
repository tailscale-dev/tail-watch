package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	readmeChecksLead = regexp.MustCompile(`^\*\*(\w+) checks\.\*\*`)
	readmeSinksLead  = regexp.MustCompile(`^\*\*One alert per outage\.\*\*`)
	readmeLayersLead = regexp.MustCompile(`^\*\*A named failure layer\.\*\*`)
)

// TestREADMEAgrees keeps the root README's overview in step with the code: the
// check kinds parseCheck accepts, the sink types the config accepts, the
// failure layers the classifier assigns and the alert states a target can hold.
func TestREADMEAgrees(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)
	whatYouGet := readmeSection(t, readme, "What you get")

	kinds := knownCheckKinds()
	checks, count := readmeBullet(whatYouGet, readmeChecksLead)
	numbers := map[string]int{
		"One": 1, "Two": 2, "Three": 3, "Four": 4, "Five": 5,
		"Six": 6, "Seven": 7, "Eight": 8, "Nine": 9, "Ten": 10,
	}
	if count != nil && numbers[count[1]] != len(kinds) {
		t.Errorf("README.md: the %s bullet under \"What you get\" has the wrong count: "+
			"parseCheck accepts %d kinds (%s)", count[0], len(kinds), strings.Join(kinds, ", "))
	}

	sinkNames := map[string]string{
		sinkWebhook: "webhook", sinkSlack: "Slack", sinkTeams: "Microsoft Teams", sinkPagerDuty: "PagerDuty",
	}
	var sinks []string
	for _, typ := range knownSinkTypes() {
		name, ok := sinkNames[typ]
		if !ok {
			t.Errorf("sink type %q has no display name: add it to sinkNames in readme_test.go "+
				"and name it on the **One alert per outage.** bullet in README.md", typ)
			continue
		}
		sinks = append(sinks, name)
	}

	var codeKinds, layers, states []string
	for _, k := range kinds {
		codeKinds = append(codeKinds, "`"+k+"`")
	}
	// exhaustive (mapliteral) fails lint until a new layer constant has an entry here.
	for l, documented := range map[layer]bool{
		layerNone:     false,
		layerUnrouted: true,
		layerControl:  true,
		layerTunnel:   true,
		layerLAN:      true,
		layerService:  true,
	} {
		if documented {
			layers = append(layers, "`"+string(l)+"`")
		}
	}
	for s := StateUnknown; !strings.HasPrefix(s.String(), "State("); s++ {
		states = append(states, "`"+s.String()+"`")
	}

	sinksBullet, _ := readmeBullet(whatYouGet, readmeSinksLead)
	layersBullet, _ := readmeBullet(whatYouGet, readmeLayersLead)
	tests := []struct {
		where string
		text  string
		want  []string
	}{
		{where: `the **<Number> checks.** bullet under "What you get"`, text: checks, want: codeKinds},
		{where: `the **One alert per outage.** bullet under "What you get"`, text: sinksBullet, want: sinks},
		{where: `the **A named failure layer.** bullet under "What you get"`, text: layersBullet, want: layers},
		{where: `the "How it works" paragraph`, text: readmeSection(t, readme, "How it works"), want: states},
	}
	for _, tc := range tests {
		if tc.text == "" {
			t.Errorf("README.md is missing %s", tc.where)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(tc.text, w) {
				t.Errorf("README.md: %s does not mention %s", tc.where, w)
			}
		}
	}
}

// readmeSection returns the body of README.md's "## heading" section with its
// line wraps collapsed, so each bullet reads as one line.
func readmeSection(t *testing.T, readme, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(readme, "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("README.md has no %q section", heading)
	}
	body, _, _ := strings.Cut(rest, "\n## ")
	return strings.Join(strings.Fields(body), " ")
}

// readmeBullet returns the bullet in section whose bold lead matches lead, and
// the match.
func readmeBullet(section string, lead *regexp.Regexp) (string, []string) {
	for _, b := range strings.Split(section, "- **")[1:] {
		b = "**" + strings.TrimSpace(b)
		if m := lead.FindStringSubmatch(b); m != nil {
			return b, m
		}
	}
	return "", nil
}
