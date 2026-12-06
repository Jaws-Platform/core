package config

import "testing"

func TestResolveMirrorRejectsUnsuitablePolicy(t *testing.T) {
	p := &Platform{Pipelines: map[string]pipeline{
		"mirror": {Workload: "private-mirror", Writes: []string{"archive"}},
	}}
	proj := &Project{declaration: &declaration{}, Job: map[string]operation{}}
	for _, inputs := range [][]any{{"../docs/"}, {"docs*/*/"}, {"docs"}, {"docs/", "docs/nested/"}, {}} {
		proj.Job["mirror"] = operation{operationBinding: operationBinding{Pipeline: "mirror"}, Inputs: map[string]any{"paths": inputs}}
		if _, err := p.ResolveMirror(proj, "mirror"); err == nil {
			t.Fatalf("accepted unsuitable mirror paths %v", inputs)
		}
	}
	pipe := pipeline{Paths: []string{"docs/"}}
	if err := pipe.checkInput("paths", []any{"outside/"}); err == nil {
		t.Fatal("accepted a path outside the owner grant")
	}
}
