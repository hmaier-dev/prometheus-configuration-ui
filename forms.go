package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// The forms are plain HTML forms. These functions translate between the
// form fields and YAML nodes. Unknown keys are kept, either in the
// "weitere Parameter" YAML field or (for nested blocks such as tls_config)
// silently, so nothing that the form does not know gets lost.

func newID() string { return strconv.FormatInt(time.Now().UnixNano(), 36) }

func checked(r *http.Request, name string) bool { return r.PostFormValue(name) != "" }

func field(r *http.Request, name string) string { return strings.TrimSpace(r.PostFormValue(name)) }

func intNode(v, what string) (*yaml.Node, error) {
	if v = strings.TrimSpace(v); v == "" {
		return nil, nil
	}
	if _, err := strconv.Atoi(v); err != nil {
		return nil, fmt.Errorf("%s muss eine ganze Zahl sein", what)
	}
	return typedScalar(v, "!!int"), nil
}

func boolNode(b bool) *yaml.Node { return typedScalar(strconv.FormatBool(b), "!!bool") }

// ---------------------------------------------------------------- jobs

var jobKeys = []string{"job_name", "scrape_interval", "scrape_timeout", "metrics_path", "scheme", "honor_labels",
	"honor_timestamps", "sample_limit", "params", "static_configs", "file_sd_configs", "basic_auth",
	"authorization", "tls_config", "relabel_configs", "metric_relabel_configs"}

var tlsKeys = []string{"ca_file", "cert_file", "key_file", "server_name", "insecure_skip_verify"}

var relabelActions = []string{"replace", "keep", "drop", "keepequal", "dropequal", "hashmod", "labelmap",
	"labeldrop", "labelkeep", "lowercase", "uppercase"}

type TargetGroupForm struct {
	ID, Targets, Labels string
	New                 bool // freshly added row: focus it
}

type FileSDForm struct {
	ID, Files, Refresh string
	New                bool
	Info               []SDFileInfo // resolved files, for display
}

// SDFileInfo describes one entry of a file_sd_configs files list.
type SDFileInfo struct {
	Raw, Path      string
	Glob, Exists   bool
	Count, Matches int
}
type RelabelForm struct {
	ID, SourceLabels, Separator, Regex, TargetLabel, Replacement, Action, Modulus string
}

type JobForm struct {
	Index                                                       int // -1 = new
	File, OrigFile, NewFile                                     string
	ToFileSD                                                    bool   // move static targets into a file_sd file
	ToFileSDName, SuggestedSDFile                               string // relative to the config dir
	JobName, ScrapeInterval, ScrapeTimeout, MetricsPath, Scheme string
	SampleLimit                                                 string
	HonorLabels, HonorTimestamps                                bool
	Params                                                      string
	Static                                                      []TargetGroupForm
	FileSD                                                      []FileSDForm
	BasicUser, BasicPassword, BasicPasswordFile                 string
	AuthzType, AuthzCredentials, AuthzCredentialsFile           string
	TLSCAFile, TLSCertFile, TLSKeyFile, TLSServerName           string
	TLSInsecure                                                 bool
	Relabel, MetricRelabel                                      []RelabelForm
	ExtraYAML                                                   string
	Error                                                       string
	// for the template
	GlobalInterval, GlobalTimeout string
	Actions                       []string
	Snippets                      []string
	Files                         []string
	ConfigPath, ScrapeDir         string
}

func relabelFromNode(seq *yaml.Node) []RelabelForm {
	var out []RelabelForm
	if seq == nil {
		return out
	}
	for _, r := range seq.Content {
		out = append(out, RelabelForm{ID: newID() + strconv.Itoa(len(out)),
			SourceLabels: strings.Join(mapList(r, "source_labels"), ", "), Separator: mapStr(r, "separator"),
			Regex: mapStr(r, "regex"), TargetLabel: mapStr(r, "target_label"), Replacement: mapStr(r, "replacement"),
			Action: mapStr(r, "action"), Modulus: mapStr(r, "modulus")})
	}
	return out
}

func jobFormFromNode(j *yaml.Node) *JobForm {
	f := &JobForm{JobName: mapStr(j, "job_name"), ScrapeInterval: mapStr(j, "scrape_interval"),
		ScrapeTimeout: mapStr(j, "scrape_timeout"), MetricsPath: mapStr(j, "metrics_path"), Scheme: mapStr(j, "scheme"),
		SampleLimit: mapStr(j, "sample_limit"), HonorLabels: mapStr(j, "honor_labels") == "true",
		HonorTimestamps: mapStr(j, "honor_timestamps") != "false"}
	if p := mapGet(j, "params"); p != nil {
		for _, k := range mapKeys(p) {
			f.Params += k + "=" + strings.Join(mapList(p, k), ",") + "\n"
		}
	}
	if sc := mapGet(j, "static_configs"); sc != nil {
		for i, g := range sc.Content {
			f.Static = append(f.Static, TargetGroupForm{ID: newID() + strconv.Itoa(i),
				Targets: strings.Join(mapList(g, "targets"), "\n"), Labels: kvText(mapGet(g, "labels"))})
		}
	}
	if sd := mapGet(j, "file_sd_configs"); sd != nil {
		for i, g := range sd.Content {
			f.FileSD = append(f.FileSD, FileSDForm{ID: newID() + strconv.Itoa(i),
				Files: strings.Join(mapList(g, "files"), "\n"), Refresh: mapStr(g, "refresh_interval")})
		}
	}
	ba, az, tls := mapGet(j, "basic_auth"), mapGet(j, "authorization"), mapGet(j, "tls_config")
	f.BasicUser, f.BasicPassword, f.BasicPasswordFile = mapStr(ba, "username"), mapStr(ba, "password"), mapStr(ba, "password_file")
	f.AuthzType, f.AuthzCredentials, f.AuthzCredentialsFile = mapStr(az, "type"), mapStr(az, "credentials"), mapStr(az, "credentials_file")
	f.TLSCAFile, f.TLSCertFile, f.TLSKeyFile = mapStr(tls, "ca_file"), mapStr(tls, "cert_file"), mapStr(tls, "key_file")
	f.TLSServerName, f.TLSInsecure = mapStr(tls, "server_name"), mapStr(tls, "insecure_skip_verify") == "true"
	f.Relabel = relabelFromNode(mapGet(j, "relabel_configs"))
	f.MetricRelabel = relabelFromNode(mapGet(j, "metric_relabel_configs"))
	f.ExtraYAML = nodeYAML(subMap(j, jobKeys...))
	return f
}

func relabelFromRequest(r *http.Request, prefix string) []RelabelForm {
	var out []RelabelForm
	for _, id := range r.PostForm[prefix+"_id"] {
		g := func(n string) string { return field(r, prefix+"_"+n+"_"+id) }
		out = append(out, RelabelForm{ID: id, SourceLabels: g("source_labels"), Separator: r.PostFormValue(prefix + "_separator_" + id),
			Regex: g("regex"), TargetLabel: g("target_label"), Replacement: r.PostFormValue(prefix + "_replacement_" + id),
			Action: g("action"), Modulus: g("modulus")})
	}
	return out
}

func jobFormFromRequest(r *http.Request) *JobForm {
	f := &JobForm{JobName: field(r, "job_name"), ScrapeInterval: field(r, "scrape_interval"),
		ScrapeTimeout: field(r, "scrape_timeout"), MetricsPath: field(r, "metrics_path"), Scheme: field(r, "scheme"),
		SampleLimit: field(r, "sample_limit"), HonorLabels: checked(r, "honor_labels"),
		HonorTimestamps: checked(r, "honor_timestamps"), Params: r.PostFormValue("params"),
		BasicUser: field(r, "basic_username"), BasicPassword: r.PostFormValue("basic_password"),
		BasicPasswordFile: field(r, "basic_password_file"), AuthzType: field(r, "authz_type"),
		AuthzCredentials: r.PostFormValue("authz_credentials"), AuthzCredentialsFile: field(r, "authz_credentials_file"),
		TLSCAFile: field(r, "tls_ca_file"), TLSCertFile: field(r, "tls_cert_file"), TLSKeyFile: field(r, "tls_key_file"),
		TLSServerName: field(r, "tls_server_name"), TLSInsecure: checked(r, "tls_insecure"),
		ExtraYAML: r.PostFormValue("extra_yaml")}
	f.Index, _ = strconv.Atoi(r.PostFormValue("index"))
	f.File, f.OrigFile, f.NewFile = r.PostFormValue("file"), r.PostFormValue("orig_file"), strings.TrimSpace(r.PostFormValue("new_file"))
	f.ToFileSD, f.ToFileSDName = r.PostFormValue("to_filesd") == "1", strings.TrimSpace(r.PostFormValue("to_filesd_name"))
	for _, id := range r.PostForm["static_id"] {
		f.Static = append(f.Static, TargetGroupForm{ID: id, Targets: r.PostFormValue("static_targets_" + id),
			Labels: r.PostFormValue("static_labels_" + id)})
	}
	for _, id := range r.PostForm["filesd_id"] {
		f.FileSD = append(f.FileSD, FileSDForm{ID: id, Files: r.PostFormValue("filesd_files_" + id),
			Refresh: field(r, "filesd_refresh_"+id)})
	}
	f.Relabel = relabelFromRequest(r, "relabel")
	f.MetricRelabel = relabelFromRequest(r, "mrelabel")
	return f
}

func relabelToNode(list []RelabelForm, what string) (*yaml.Node, error) {
	seq := seqNode()
	for i, rf := range list {
		m := mapNode()
		put(m, "source_labels", strSeq(splitItems(rf.SourceLabels)))
		if rf.Separator != "" {
			put(m, "separator", scalarNode(rf.Separator))
		}
		putStr(m, "regex", rf.Regex)
		putStr(m, "target_label", rf.TargetLabel)
		if rf.Replacement != "" {
			put(m, "replacement", scalarNode(rf.Replacement))
		}
		if rf.Action != "" && rf.Action != "replace" {
			put(m, "action", scalarNode(rf.Action))
		}
		mod, err := intNode(rf.Modulus, fmt.Sprintf("%s Regel %d: modulus", what, i+1))
		if err != nil {
			return nil, err
		}
		put(m, "modulus", mod)
		if len(m.Content) > 0 {
			seq.Content = append(seq.Content, m)
		}
	}
	return seq, nil
}

// toNode builds the scrape_config. orig (may be nil) supplies unknown keys of
// nested blocks that the form does not show.
func (f *JobForm) toNode(orig *yaml.Node) (*yaml.Node, error) {
	if f.JobName == "" {
		return nil, errors.New("job_name ist ein Pflichtfeld")
	}
	j := mapNode()
	putStr(j, "job_name", f.JobName)
	putStr(j, "scrape_interval", f.ScrapeInterval)
	putStr(j, "scrape_timeout", f.ScrapeTimeout)
	putStr(j, "metrics_path", f.MetricsPath)
	putStr(j, "scheme", f.Scheme)
	if f.HonorLabels {
		put(j, "honor_labels", boolNode(true))
	}
	if !f.HonorTimestamps {
		put(j, "honor_timestamps", boolNode(false))
	}
	sl, err := intNode(f.SampleLimit, "sample_limit")
	if err != nil {
		return nil, err
	}
	put(j, "sample_limit", sl)

	params, err := parseKV(f.Params, "Params")
	if err != nil {
		return nil, err
	}
	pm := mapNode()
	for i := 0; i+1 < len(params.Content); i += 2 {
		put(pm, params.Content[i].Value, strSeq(splitItems(params.Content[i+1].Value)))
	}
	put(j, "params", pm)

	static := seqNode()
	for i, g := range f.Static {
		m := mapNode()
		put(m, "targets", strSeq(splitItems(g.Targets)))
		labels, err := parseKV(g.Labels, fmt.Sprintf("Labels der Target-Gruppe %d", i+1))
		if err != nil {
			return nil, err
		}
		put(m, "labels", labels)
		if len(m.Content) > 0 {
			static.Content = append(static.Content, m)
		}
	}
	put(j, "static_configs", static)

	sd := seqNode()
	for _, g := range f.FileSD {
		m := mapNode()
		put(m, "files", strSeq(splitItems(g.Files)))
		putStr(m, "refresh_interval", g.Refresh)
		if len(m.Content) > 0 {
			sd.Content = append(sd.Content, m)
		}
	}
	put(j, "file_sd_configs", sd)

	if (f.BasicUser != "" || f.BasicPassword != "" || f.BasicPasswordFile != "") &&
		(f.AuthzCredentials != "" || f.AuthzCredentialsFile != "") {
		return nil, errors.New("Basic Auth und Authorization-Header gleichzeitig sind nicht erlaubt")
	}
	ba := subMap(mapGet(orig, "basic_auth"), "username", "password", "password_file")
	if f.BasicUser != "" || f.BasicPassword != "" || f.BasicPasswordFile != "" {
		putStr(ba, "username", f.BasicUser)
		putStr(ba, "password", f.BasicPassword)
		putStr(ba, "password_file", f.BasicPasswordFile)
		put(j, "basic_auth", ba)
	}
	az := subMap(mapGet(orig, "authorization"), "type", "credentials", "credentials_file")
	if f.AuthzCredentials != "" || f.AuthzCredentialsFile != "" {
		if f.AuthzType != "" && f.AuthzType != "Bearer" {
			put(az, "type", scalarNode(f.AuthzType))
		}
		putStr(az, "credentials", f.AuthzCredentials)
		putStr(az, "credentials_file", f.AuthzCredentialsFile)
		put(j, "authorization", az)
	}
	tls := subMap(mapGet(orig, "tls_config"), tlsKeys...)
	putStr(tls, "ca_file", f.TLSCAFile)
	putStr(tls, "cert_file", f.TLSCertFile)
	putStr(tls, "key_file", f.TLSKeyFile)
	putStr(tls, "server_name", f.TLSServerName)
	if f.TLSInsecure {
		put(tls, "insecure_skip_verify", boolNode(true))
	}
	put(j, "tls_config", tls)

	rl, err := relabelToNode(f.Relabel, "relabel_configs")
	if err != nil {
		return nil, err
	}
	put(j, "relabel_configs", rl)
	mrl, err := relabelToNode(f.MetricRelabel, "metric_relabel_configs")
	if err != nil {
		return nil, err
	}
	put(j, "metric_relabel_configs", mrl)

	extra, err := parseYAMLMapping(f.ExtraYAML, "Weitere Parameter")
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(extra.Content); i += 2 {
		k := extra.Content[i].Value
		for _, known := range jobKeys {
			if k == known {
				return nil, fmt.Errorf("%q bitte in den Formularfeldern pflegen, nicht unter „Weitere Parameter“", k)
			}
		}
		j.Content = append(j.Content, extra.Content[i], extra.Content[i+1])
	}
	return j, nil
}

// snippets for the "weitere Parameter" field of a job
var jobSnippets = []struct{ Name, YAML string }{
	{"Kubernetes Pods", "kubernetes_sd_configs:\n  - role: pod\n"},
	{"Consul", "consul_sd_configs:\n  - server: consul.service:8500\n    services: []\n"},
	{"DNS SRV", "dns_sd_configs:\n  - names: ['_prometheus._tcp.example.com']\n    type: SRV\n"},
	{"HTTP SD", "http_sd_configs:\n  - url: http://example.com/targets\n    refresh_interval: 60s\n"},
	{"Limits", "label_limit: 0\ntarget_limit: 0\nbody_size_limit: 0\n"},
	{"Proxy", "proxy_url: http://proxy.example.com:3128\n"},
}

// ---------------------------------------------------------------- rules

var ruleKeys = []string{"alert", "record", "expr", "for", "keep_firing_for", "labels", "annotations"}

type RuleForm struct {
	File                 string
	Group, Index         int // Index -1 = new
	GroupName            string
	Kind, Name, Expr     string
	For, KeepFiringFor   string
	Severity, Labels     string
	Summary, Description string
	RunbookURL           string
	Annotations          string
	ExtraYAML            string
	Error                string
}

func ruleFormFromNode(r *yaml.Node) *RuleForm {
	f := &RuleForm{Kind: "alert", Name: mapStr(r, "alert"), Expr: mapStr(r, "expr"), For: mapStr(r, "for"),
		KeepFiringFor: mapStr(r, "keep_firing_for")}
	if mapGet(r, "record") != nil {
		f.Kind, f.Name = "record", mapStr(r, "record")
	}
	labels, ann := mapGet(r, "labels"), mapGet(r, "annotations")
	f.Severity = mapStr(labels, "severity")
	f.Labels = kvText(labels, "severity")
	f.Summary, f.Description, f.RunbookURL = mapStr(ann, "summary"), mapStr(ann, "description"), mapStr(ann, "runbook_url")
	f.Annotations = kvText(ann, "summary", "description", "runbook_url")
	f.ExtraYAML = nodeYAML(subMap(r, ruleKeys...))
	return f
}

func ruleFormFromRequest(r *http.Request) *RuleForm {
	f := &RuleForm{File: r.PostFormValue("file"), Kind: field(r, "kind"), Name: field(r, "name"),
		Expr: strings.TrimSpace(r.PostFormValue("expr")), For: field(r, "for"), KeepFiringFor: field(r, "keep_firing_for"),
		Severity: field(r, "severity"), Labels: r.PostFormValue("labels"), Summary: field(r, "summary"),
		Description: strings.TrimSpace(r.PostFormValue("description")), RunbookURL: field(r, "runbook_url"),
		Annotations: r.PostFormValue("annotations"), ExtraYAML: r.PostFormValue("extra_yaml")}
	f.Group, _ = strconv.Atoi(r.PostFormValue("group"))
	f.Index, _ = strconv.Atoi(r.PostFormValue("index"))
	return f
}

func (f *RuleForm) toNode() (*yaml.Node, error) {
	if f.Name == "" {
		return nil, errors.New("Name ist ein Pflichtfeld")
	}
	if f.Expr == "" {
		return nil, errors.New("PromQL-Ausdruck (expr) ist ein Pflichtfeld")
	}
	n := mapNode()
	if f.Kind == "record" {
		put(n, "record", scalarNode(f.Name))
	} else {
		put(n, "alert", scalarNode(f.Name))
	}
	put(n, "expr", scalarNode(f.Expr))
	if f.Kind != "record" {
		putStr(n, "for", f.For)
		putStr(n, "keep_firing_for", f.KeepFiringFor)
	}
	labels := mapNode()
	putStr(labels, "severity", f.Severity)
	more, err := parseKV(f.Labels, "Labels")
	if err != nil {
		return nil, err
	}
	labels.Content = append(labels.Content, more.Content...)
	put(n, "labels", labels)
	if f.Kind != "record" {
		ann := mapNode()
		putStr(ann, "summary", f.Summary)
		if f.Description != "" {
			put(ann, "description", scalarNode(f.Description))
		}
		putStr(ann, "runbook_url", f.RunbookURL)
		more, err := parseKV(f.Annotations, "Weitere Annotations")
		if err != nil {
			return nil, err
		}
		ann.Content = append(ann.Content, more.Content...)
		put(n, "annotations", ann)
	}
	extra, err := parseYAMLMapping(f.ExtraYAML, "Weitere Parameter")
	if err != nil {
		return nil, err
	}
	n.Content = append(n.Content, extra.Content...)
	return n, nil
}

// ---------------------------------------------------------------- file_sd

type SDForm struct {
	File   string
	Groups []TargetGroupForm
	Error  string
}

func sdFormFromNode(file string, root *yaml.Node) *SDForm {
	f := &SDForm{File: file}
	if root != nil && root.Kind == yaml.SequenceNode {
		for i, g := range root.Content {
			f.Groups = append(f.Groups, TargetGroupForm{ID: newID() + strconv.Itoa(i),
				Targets: strings.Join(mapList(g, "targets"), "\n"), Labels: kvText(mapGet(g, "labels"))})
		}
	}
	if len(f.Groups) == 0 {
		f.Groups = append(f.Groups, TargetGroupForm{ID: newID()})
	}
	return f
}

func sdFormFromRequest(r *http.Request) *SDForm {
	f := &SDForm{File: r.PostFormValue("file")}
	for _, id := range r.PostForm["static_id"] {
		f.Groups = append(f.Groups, TargetGroupForm{ID: id, Targets: r.PostFormValue("static_targets_" + id),
			Labels: r.PostFormValue("static_labels_" + id)})
	}
	return f
}

func (f *SDForm) toNode() (*yaml.Node, error) {
	seq := seqNode()
	for i, g := range f.Groups {
		t := splitItems(g.Targets)
		if len(t) == 0 {
			continue
		}
		m := mapNode()
		put(m, "targets", strSeq(t))
		labels, err := parseKV(g.Labels, fmt.Sprintf("Labels der Gruppe %d", i+1))
		if err != nil {
			return nil, err
		}
		put(m, "labels", labels)
		seq.Content = append(seq.Content, m)
	}
	return seq, nil
}

// ---------------------------------------------------------------- global

type GlobalForm struct {
	ScrapeInterval, ScrapeTimeout, EvaluationInterval string
	ExternalLabels, ExtraYAML, RuleFiles              string
	Sections                                          []Section
	AddableSections                                   []string
	Error                                             string
}

type Section struct{ Key, YAML string }

var globalKeys = []string{"scrape_interval", "scrape_timeout", "evaluation_interval", "external_labels"}

var sectionTemplates = map[string]string{
	"alerting":            "alertmanagers:\n  - static_configs:\n      - targets: ['alertmanager:9093']\n",
	"remote_write":        "- url: https://remote.example.com/api/v1/write\n",
	"remote_read":         "- url: https://remote.example.com/api/v1/read\n",
	"storage":             "tsdb:\n  out_of_order_time_window: 0s\n",
	"tracing":             "endpoint: tempo:4317\ninsecure: true\n",
	"otlp":                "promote_resource_attributes: []\n",
	"runtime":             "gogc: 75\n",
	"scrape_config_files": "- scrape_configs/*.yml\n",
}

var sectionOrder = []string{"alerting", "remote_write", "remote_read", "storage", "tracing", "otlp", "runtime", "scrape_config_files"}

func globalFormFromDoc(root *yaml.Node) *GlobalForm {
	g := mapGet(root, "global")
	f := &GlobalForm{ScrapeInterval: mapStr(g, "scrape_interval"), ScrapeTimeout: mapStr(g, "scrape_timeout"),
		EvaluationInterval: mapStr(g, "evaluation_interval"), ExternalLabels: kvText(mapGet(g, "external_labels")),
		ExtraYAML: nodeYAML(subMap(g, globalKeys...)), RuleFiles: strings.Join(mapList(root, "rule_files"), "\n")}
	have := map[string]bool{}
	for _, k := range mapKeys(root) {
		if k == "global" || k == "scrape_configs" || k == "rule_files" {
			continue
		}
		have[k] = true
		f.Sections = append(f.Sections, Section{Key: k, YAML: nodeYAML(mapGet(root, k))})
	}
	for _, k := range sectionOrder {
		if !have[k] {
			f.AddableSections = append(f.AddableSections, k)
		}
	}
	return f
}
