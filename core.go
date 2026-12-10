package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Server struct {
	cfg      AppConfig
	auth     *Auth
	settings *SettingsStore
	repo     *Repo
	drafts   *DraftStore
	tmpl     *templates
}

func (s *Server) effective(uid, p string) (content []byte, exists, fromDraft bool, err error) {
	if d, ok := s.drafts.Get(uid, p); ok {
		return []byte(d.Content), true, true, nil
	}
	b, ok, err := s.repo.ReadFile(p)
	return b, ok, false, err
}

type fileRef struct {
	Path    string `json:"path"`
	Pattern string `json:"pattern"` // as written in the config
	Repo    string `json:"-"`       // pattern resolved to a repo path
	Exists  bool   `json:"exists"`
}

// resolvedFiles are the files the Prometheus config references.
type resolvedFiles struct {
	Rules  []fileRef // rule_files
	Scrape []fileRef // scrape_config_files
	SD     []fileRef // file_sd_configs of all jobs
	// entries of rule_files / scrape_config_files that match no repo file
	Problems []string
}

// toRepoPattern maps a path from the config to a repo path. Relative paths
// are relative to base (the directory of the file that contains them);
// absolute paths must lie below the mount path of the repo in Prometheus.
func toRepoPattern(st Settings, base, p string) (string, bool) {
	if path.IsAbs(p) {
		mp := strings.TrimSuffix(st.MountPath, "/")
		if mp != "" && strings.HasPrefix(p, mp+"/") {
			return path.Join(path.Dir(st.ConfigPath), strings.TrimPrefix(p, mp+"/")), true
		}
		return "", false
	}
	return path.Join(base, p), true
}

func hasMeta(p string) bool { return strings.ContainsAny(p, "*?[") }

type jobsDoc struct {
	ScrapeConfigs []struct {
		FileSD []struct {
			Files []string `yaml:"files"`
		} `yaml:"file_sd_configs"`
	} `yaml:"scrape_configs"`
}

func (d jobsDoc) sdPatterns() []string {
	var out []string
	for _, sc := range d.ScrapeConfigs {
		for _, f := range sc.FileSD {
			out = append(out, f.Files...)
		}
	}
	return out
}

func (s *Server) resolveFiles(uid string) resolvedFiles {
	var res resolvedFiles
	st := s.settings.Get()
	content, ok, _, _ := s.effective(uid, st.ConfigPath)
	if !ok {
		return res
	}
	var pc struct {
		RuleFiles         []string `yaml:"rule_files"`
		ScrapeConfigFiles []string `yaml:"scrape_config_files"`
	}
	_ = yaml.Unmarshal(content, &pc)
	var main jobsDoc
	_ = yaml.Unmarshal(content, &main)

	all := map[string]bool{}
	for _, f := range s.repo.ListFiles() {
		all[f] = true
	}
	for _, f := range s.drafts.Paths(uid) {
		all[f] = true
	}
	var problem func(raw, msg string)
	resolve := func(base string, patterns []string, seen map[string]bool) []fileRef {
		var out []fileRef
		for _, raw := range patterns {
			pat, ok := toRepoPattern(st, base, raw)
			if !ok {
				problem(raw, fmt.Sprintf("absoluter Pfad liegt nicht unter PROM_MOUNT_PATH (%s)", st.MountPath))
				continue
			}
			if !hasMeta(pat) {
				if !seen[pat] {
					seen[pat] = true
					out = append(out, fileRef{Path: pat, Pattern: raw, Repo: pat, Exists: all[pat]})
				}
				continue
			}
			var matches []string
			for f := range all {
				if m, _ := path.Match(pat, f); m && !seen[f] {
					matches = append(matches, f)
				}
			}
			if len(matches) == 0 && !hasAnyMatch(pat, seen) {
				problem(raw, fmt.Sprintf("keine Datei im Repository passt auf %s", pat))
			}
			sort.Strings(matches)
			for _, f := range matches {
				seen[f] = true
				out = append(out, fileRef{Path: f, Pattern: raw, Repo: pat, Exists: true})
			}
		}
		return out
	}
	cfgDir := path.Dir(st.ConfigPath)
	key := ""
	problem = func(raw, msg string) {
		if key != "" {
			res.Problems = append(res.Problems, fmt.Sprintf("%s: %q – %s", key, raw, msg))
		}
	}
	key = "rule_files"
	res.Rules = resolve(cfgDir, pc.RuleFiles, map[string]bool{})
	key = "scrape_config_files"
	res.Scrape = resolve(cfgDir, pc.ScrapeConfigFiles, map[string]bool{st.ConfigPath: true})
	key = "" // file_sd globs may legitimately match nothing yet

	// file_sd paths in scrape config files are relative to that file (like Prometheus does it)
	seen := map[string]bool{}
	res.SD = resolve(cfgDir, main.sdPatterns(), seen)
	for _, f := range res.Scrape {
		b, ok, _, _ := s.effective(uid, f.Path)
		if !ok {
			continue
		}
		var jd jobsDoc
		_ = yaml.Unmarshal(b, &jd)
		res.SD = append(res.SD, resolve(path.Dir(f.Path), jd.sdPatterns(), seen)...)
	}
	return res
}

func refPaths(refs []fileRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Path
	}
	return out
}

func hasAnyMatch(pat string, seen map[string]bool) bool {
	for f := range seen {
		if m, _ := path.Match(pat, f); m {
			return true
		}
	}
	return false
}

func (s *Server) storeDraft(uid, p string, content []byte) error {
	repoContent, repoExists, err := s.repo.ReadFile(p)
	if err != nil {
		return err
	}
	s.drafts.Set(uid, p, string(content), repoContent, repoExists)
	return nil
}

type ValidationResult struct {
	OK       bool     `json:"ok"`
	Promtool bool     `json:"promtool"`
	Output   string   `json:"output"`
	Checked  []string `json:"checked"`
}

func (s *Server) validate(ctx context.Context, uid string) (*ValidationResult, error) {
	tmp, err := os.MkdirTemp("", "promgui-validate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := s.repo.Snapshot(tmp); err != nil {
		return nil, err
	}
	res := &ValidationResult{OK: true}
	var out strings.Builder
	for p, d := range s.drafts.All(uid) {
		full := filepath.Join(tmp, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(d.Content), 0o644); err != nil {
			return nil, err
		}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(d.Content), &n); err != nil {
			res.OK = false
			fmt.Fprintf(&out, "%s: YAML-Fehler: %v\n", p, err)
		}
	}
	st := s.settings.Get()
	resolved := s.resolveFiles(uid)
	rules := resolved.Rules
	for _, pr := range resolved.Problems {
		fmt.Fprintf(&out, "Hinweis: %s\n", pr)
	}
	// job names must be unique across prometheus.yml and all scrape_config_files
	seenJobs := map[string]string{}
	for _, f := range append([]string{st.ConfigPath}, refPaths(resolved.Scrape)...) {
		b, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(f)))
		if err != nil {
			if f != st.ConfigPath {
				res.OK = false
				fmt.Fprintf(&out, "Scrape-Datei %s existiert nicht\n", f)
			}
			continue
		}
		var jd struct {
			ScrapeConfigs []struct {
				JobName string `yaml:"job_name"`
			} `yaml:"scrape_configs"`
		}
		_ = yaml.Unmarshal(b, &jd)
		for _, j := range jd.ScrapeConfigs {
			if first, dup := seenJobs[j.JobName]; dup {
				res.OK = false
				fmt.Fprintf(&out, "Job %q gibt es mehrfach: in %s und %s\n", j.JobName, first, f)
			} else {
				seenJobs[j.JobName] = f
			}
		}
	}
	promtool, err := exec.LookPath(s.cfg.PromtoolPath)
	res.Promtool = err == nil
	if !res.Promtool {
		out.WriteString("promtool nicht gefunden – es wurde nur die YAML-Syntax geprüft.\n")
		res.Output = out.String()
		return res, nil
	}
	run := func(args ...string) {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, promtool, args...)
		cmd.Dir = tmp
		b, err := cmd.CombinedOutput()
		fmt.Fprintf(&out, "$ promtool %s\n%s\n", strings.Join(args, " "), strings.TrimSpace(string(b)))
		if err != nil {
			res.OK = false
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, st.ConfigPath)); err == nil {
		run("check", "config", "--syntax-only", "--lint=none", st.ConfigPath)
		res.Checked = append(res.Checked, st.ConfigPath)
	}
	// --syntax-only skips scrape_config_files. A scrape config file has the
	// same shape as a config with only scrape_configs, so check each directly.
	var scrapeFiles []string
	for _, f := range resolved.Scrape {
		if _, err := os.Stat(filepath.Join(tmp, f.Path)); err == nil {
			scrapeFiles = append(scrapeFiles, f.Path)
		}
	}
	if len(scrapeFiles) > 0 {
		run(append([]string{"check", "config", "--syntax-only", "--lint=none"}, scrapeFiles...)...)
		res.Checked = append(res.Checked, scrapeFiles...)
	}
	var ruleFiles []string
	for _, f := range rules {
		if _, err := os.Stat(filepath.Join(tmp, f.Path)); err == nil {
			ruleFiles = append(ruleFiles, f.Path)
		} else {
			res.OK = false
			fmt.Fprintf(&out, "Regeldatei %s (aus rule_files: %s) existiert nicht\n", f.Path, f.Pattern)
		}
	}
	if len(ruleFiles) > 0 {
		run(append([]string{"check", "rules", "--lint=none"}, ruleFiles...)...)
		res.Checked = append(res.Checked, ruleFiles...)
	}
	res.Output = out.String()
	return res, nil
}

// loadDoc parses the user's view of file p. A missing file yields an empty document.
func (s *Server) loadDoc(uid, p string) (*yaml.Node, bool, error) {
	content, exists, _, err := s.effective(uid, p)
	if err != nil {
		return nil, false, err
	}
	doc, err := parseYAMLDoc(content)
	if err != nil {
		return nil, exists, fmt.Errorf("%s ist kein gültiges YAML: %w", p, err)
	}
	return doc, exists, nil
}

// editDoc lets fn modify the YAML document of file p and stores the result as
// the user's draft. Comments, key order and blank lines are preserved.
func (s *Server) editDoc(uid, p string, fn func(doc *yaml.Node) error) error {
	content, _, _, err := s.effective(uid, p)
	if err != nil {
		return err
	}
	doc, err := parseYAMLDoc(content)
	if err != nil {
		return fmt.Errorf("%s ist kein gültiges YAML: %w", p, err)
	}
	if err := fn(doc); err != nil {
		return err
	}
	var out []byte
	if strings.EqualFold(path.Ext(p), ".json") {
		js, err := docToJSON(doc)
		if err != nil {
			return err
		}
		var v any
		_ = json.Unmarshal(js, &v)
		out, _ = json.MarshalIndent(v, "", "  ")
		out = append(out, '\n')
	} else {
		if out, err = encodeYAML(doc); err != nil {
			return err
		}
		out = restoreBlankLines(content, out)
	}
	return s.storeDraft(uid, p, out)
}

// createRuleFile creates a rule file and references it in rule_files if needed.
func (s *Server) createRuleFile(uid, name string) (string, error) {
	st := s.settings.Get()
	rel := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(name)), "/")
	p, err := safeRepoPath(path.Join(path.Dir(st.ConfigPath), rel))
	if err != nil {
		return "", err
	}
	if _, exists, _, _ := s.effective(uid, p); exists {
		return "", fmt.Errorf("Datei %s existiert bereits", p)
	}
	if err := s.storeDraft(uid, p, []byte("groups: []\n")); err != nil {
		return "", err
	}
	for _, f := range s.resolveFiles(uid).Rules {
		if f.Path == p {
			return p, nil
		}
	}
	return p, s.editDoc(uid, st.ConfigPath, func(doc *yaml.Node) error {
		root := docRoot(doc, yaml.MappingNode)
		item := scalarNode(rel)
		if rf := mapGet(root, "rule_files"); rf != nil && rf.Kind == yaml.SequenceNode {
			rf.Content = append(rf.Content, item)
			rf.Style = 0
		} else {
			mapSet(root, "rule_files", seqNode(item))
		}
		return nil
	})
}

type DraftEntry struct {
	Path            string
	New             bool
	Diff            []DiffLine
	UpstreamChanged bool
}

type DiffLine struct {
	Text  string
	Class string
}

func (s *Server) draftEntries(uid string) []DraftEntry {
	var out []DraftEntry
	for p, d := range s.drafts.All(uid) {
		repo, exists, _ := s.repo.ReadFile(p)
		cur := ""
		if exists {
			cur = hashContent(repo)
		}
		out = append(out, DraftEntry{Path: p, New: d.BaseHash == "", Diff: unifiedDiff(p, string(repo), d.Content),
			UpstreamChanged: cur != d.BaseHash})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// commitVia is the value of the Changed-Via trailer: the UI and where it runs.
func (s *Server) commitVia() string {
	via := "Prometheus Config UI"
	if u := strings.TrimSuffix(s.cfg.BaseURL, "/"); u != "" && !strings.Contains(u, "localhost") {
		via += " (" + u + ")"
	}
	return via
}

func (s *Server) defaultCommitMessage(uid string) string {
	log := s.drafts.Log(uid)
	switch len(log) {
	case 0:
		return "Prometheus-Konfiguration aktualisiert"
	case 1:
		return log[0]
	}
	return "Prometheus-Konfiguration aktualisiert\n\n- " + strings.Join(log, "\n- ")
}

// commitDrafts validates and commits all drafts of the user.
func (s *Server) commitDrafts(ctx context.Context, u *User, message string) (*CommitResult, *ValidationResult, error) {
	if strings.TrimSpace(message) == "" {
		return nil, nil, errors.New("Commit-Nachricht fehlt")
	}
	drafts := s.drafts.All(u.Sub)
	if len(drafts) == 0 {
		return nil, nil, errors.New("keine Änderungen vorhanden")
	}
	if err := s.repo.Sync(ctx); err != nil {
		return nil, nil, err
	}
	val, err := s.validate(ctx, u.Sub)
	if err != nil {
		return nil, nil, err
	}
	if !val.OK {
		return nil, val, errors.New("Validierung fehlgeschlagen – es wurde nichts committet")
	}
	req := CommitRequest{AuthorName: u.Name, AuthorEmail: u.Email, Message: message,
		Prefix: s.cfg.CommitPrefix, Via: s.commitVia(),
		Files: map[string][]byte{}, BaseHashes: map[string]string{}}
	for p, d := range drafts {
		req.Files[p] = []byte(d.Content)
		req.BaseHashes[p] = d.BaseHash
	}
	res, err := s.repo.Commit(ctx, req)
	if err != nil {
		return res, val, err
	}
	s.drafts.Discard(u.Sub, "")
	return res, val, nil
}
