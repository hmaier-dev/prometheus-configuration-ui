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
	Pattern string `json:"pattern"`
	Exists  bool   `json:"exists"`
}

func toRepoPattern(st Settings, p string) (string, bool) {
	cfgDir := path.Dir(st.ConfigPath)
	if path.IsAbs(p) {
		mp := strings.TrimSuffix(st.MountPath, "/")
		if mp != "" && strings.HasPrefix(p, mp+"/") {
			return path.Join(cfgDir, strings.TrimPrefix(p, mp+"/")), true
		}
		return "", false
	}
	return path.Join(cfgDir, p), true
}

func hasMeta(p string) bool { return strings.ContainsAny(p, "*?[") }

func (s *Server) resolveFiles(uid string) (rules, sd []fileRef) {
	st := s.settings.Get()
	content, ok, _, _ := s.effective(uid, st.ConfigPath)
	if !ok {
		return nil, nil
	}
	var pc struct {
		RuleFiles     []string `yaml:"rule_files"`
		ScrapeConfigs []struct {
			FileSD []struct {
				Files []string `yaml:"files"`
			} `yaml:"file_sd_configs"`
		} `yaml:"scrape_configs"`
	}
	_ = yaml.Unmarshal(content, &pc)

	all := map[string]bool{}
	for _, f := range s.repo.ListFiles() {
		all[f] = true
	}
	for _, f := range s.drafts.Paths(uid) {
		all[f] = true
	}
	resolve := func(patterns []string) []fileRef {
		var out []fileRef
		seen := map[string]bool{}
		for _, raw := range patterns {
			pat, ok := toRepoPattern(st, raw)
			if !ok {
				continue
			}
			if !hasMeta(pat) {
				if !seen[pat] {
					seen[pat] = true
					out = append(out, fileRef{Path: pat, Pattern: raw, Exists: all[pat]})
				}
				continue
			}
			var matches []string
			for f := range all {
				if m, _ := path.Match(pat, f); m && !seen[f] {
					matches = append(matches, f)
				}
			}
			sort.Strings(matches)
			for _, f := range matches {
				seen[f] = true
				out = append(out, fileRef{Path: f, Pattern: raw, Exists: true})
			}
		}
		return out
	}
	rules = resolve(pc.RuleFiles)
	var sdPatterns []string
	for _, sc := range pc.ScrapeConfigs {
		for _, f := range sc.FileSD {
			sdPatterns = append(sdPatterns, f.Files...)
		}
	}
	sd = resolve(sdPatterns)
	return rules, sd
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
	rules, _ := s.resolveFiles(uid)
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
	rules, _ := s.resolveFiles(uid)
	for _, f := range rules {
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
