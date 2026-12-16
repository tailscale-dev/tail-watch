package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestComposeForwardsExampleSecrets keeps examples/compose.yaml able to start
// examples/tail-watch.yaml: every *_env variable the config names reaches the
// tail-watch container, and a volume covers its state_dir.
func TestComposeForwardsExampleSecrets(t *testing.T) {
	t.Parallel()
	var compose struct {
		Services map[string]yaml.Node `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(readExample(t, "compose.yaml")), &compose); err != nil {
		t.Fatal(err)
	}
	node, ok := compose.Services["tail-watch"]
	if !ok {
		t.Fatal("examples/compose.yaml has no tail-watch service")
	}
	var svc struct {
		Environment []string `yaml:"environment"`
		Volumes     []string `yaml:"volumes"`
	}
	if err := node.Decode(&svc); err != nil {
		t.Fatalf("tail-watch service: %v", err)
	}

	cfg, err := loadConfig(filepath.Join(repoRoot(t), "examples", "tail-watch.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	refs := []secretRef{}
	for _, s := range cfg.Sinks {
		refs = append(refs, s.secretRefs()...)
	}
	if cfg.Heartbeat != nil {
		refs = append(refs, cfg.Heartbeat.URL)
	}
	for _, r := range refs {
		if r.Env != "" && !slices.Contains(svc.Environment, r.Env) {
			t.Errorf("examples/tail-watch.yaml reads %s, but examples/compose.yaml does not pass it to tail-watch",
				r.Env)
		}
	}

	if !slices.ContainsFunc(svc.Volumes, func(v string) bool {
		mount := ":" + cfg.Collector.StateDir
		return strings.HasSuffix(v, mount) || strings.Contains(v, mount+":")
	}) {
		t.Errorf("no tail-watch volume is mounted at state_dir %s: %v", cfg.Collector.StateDir, svc.Volumes)
	}
}
