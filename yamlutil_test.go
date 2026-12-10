package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sample = `# Globale Einstellungen
global:
  scrape_interval: 15s # default

# Jobs
scrape_configs:
  # Prometheus selbst
  - job_name: prometheus
    static_configs:
      - targets: ['localhost:9090']
  # Node Exporter
  - job_name: node
    metrics_path: /metrics
    static_configs:
      - targets:
          - node1:9100
`

func apply(t *testing.T, content, key, js string) string {
	t.Helper()
	doc, err := parseYAMLDoc([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	val, err := jsonToNode([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	mapSet(docRoot(doc, yaml.MappingNode), key, val)
	out, err := encodeYAML(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestMergeKeepsComments(t *testing.T) {
	// remove the prometheus job, change node, add a new one
	out := apply(t, sample, "scrape_configs", `[
	  {"job_name":"node","metrics_path":"/metrics","scrape_interval":"30s","static_configs":[{"targets":["node1:9100","node2:9100"]}]},
	  {"job_name":"bool","params":{"x":["true"]},"honor_labels":true}
	]`)
	for _, want := range []string{"# Globale Einstellungen", "# Node Exporter", "scrape_interval: 15s # default", "node2:9100", `- "true"`, "honor_labels: true", "scrape_interval: 30s"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "job_name: prometheus") {
		t.Errorf("prometheus job not removed:\n%s", out)
	}
}

func TestMultilineAndRoundtrip(t *testing.T) {
	out := apply(t, "groups: []\n", "groups", `[{"name":"g","rules":[{"alert":"A","expr":"up == 0","for":"5m","annotations":{"description":"Zeile 1\nZeile 2 {{ $labels.instance }}"}}]}]`)
	var parsed struct {
		Groups []struct {
			Rules []struct {
				Annotations map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatal(err, out)
	}
	if got := parsed.Groups[0].Rules[0].Annotations["description"]; got != "Zeile 1\nZeile 2 {{ $labels.instance }}" {
		t.Errorf("roundtrip mismatch %q\n%s", got, out)
	}
	if !strings.Contains(out, "description: |-") {
		t.Errorf("expected literal block:\n%s", out)
	}
}

func TestNodeToJSONKeepsOrder(t *testing.T) {
	doc, _ := parseYAMLDoc([]byte("b: 1\na: true\nc: '10'\nd: ~\n"))
	js, err := docToJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(js) != `{"b":1,"a":true,"c":"10","d":null}` {
		t.Errorf("got %s", js)
	}
}

func TestRestoreBlankLines(t *testing.T) {
	out := restoreBlankLines([]byte(sample), []byte(apply(t, sample, "global", `{"scrape_interval":"20s"}`)))
	if !strings.Contains(string(out), "# default\n\n# Jobs") || !strings.Contains(string(out), "scrape_interval: 20s") {
		t.Errorf("blank lines not restored:\n%s", out)
	}
}

func TestBlankLineStaysAfterAppendedItems(t *testing.T) {
	src := "global:\n  external_labels:\n    cluster: a\n\nrule_files: []\n"
	out := string(restoreBlankLines([]byte(src), []byte(apply(t, src, "global", `{"external_labels":{"cluster":"a","region":"eu"}}`))))
	if !strings.Contains(out, "cluster: a\n    region: eu\n\nrule_files") {
		t.Errorf("blank line misplaced:\n%s", out)
	}
}
