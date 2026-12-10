package main

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// The UI is rendered on the server (html/template). htmx swaps the page body
// (navigation, saving) or a fragment (editor panel, new form rows).

type templates struct{ t *template.Template }

func loadTemplates(fsys fs.FS) (*templates, error) {
	t, err := template.New("").Funcs(template.FuncMap{
		"base": path.Base,
		"short": func(s string) string {
			if len(s) > 8 {
				return s[:8]
			}
			return s
		},
		"fmtTime": func(v any) string {
			switch t := v.(type) {
			case time.Time:
				if t.IsZero() {
					return ""
				}
				return t.Local().Format("02.01.2006 15:04")
			case string:
				if p, err := time.Parse(time.RFC3339, t); err == nil {
					return p.Local().Format("02.01.2006 15:04")
				}
				return t
			}
			return ""
		},
		"sevClass": func(s string) string {
			switch s {
			case "critical":
				return "bg-red-100 text-red-800"
			case "warning":
				return "bg-amber-100 text-amber-800"
			case "info":
				return "bg-sky-100 text-sky-800"
			}
			return "bg-slate-100 text-slate-700"
		},
		"rows": func(s string, min int) int {
			n := strings.Count(s, "\n") + 2
			if n < min {
				return min
			}
			return n
		},
		"q":    url.QueryEscape,
		"list": func(v ...string) []string { return v },
		"initial": func(s string) string {
			for _, r := range s {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
		"rrow": func(prefix string, r RelabelForm, actions []string) relabelRow {
			return relabelRow{Prefix: prefix, R: r, Actions: actions}
		},
	}).ParseFS(fsys, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &templates{t: t}, nil
}

type Page struct {
	View     string
	Title    string
	User     *User
	IsAdmin  bool
	AuthMode string
	Settings Settings
	Repo     RepoStatus
	Drafts   []string
	Promtool bool
	Flash    string
	FlashErr string
	Content  template.HTML
	Data     any
}

func (p *Page) IsDraft(file string) bool { return slices.Contains(p.Drafts, file) }

var navItems = []struct{ View, Label, Icon string }{
	{"jobs", "Scrape-Jobs", "🎯"}, {"rules", "Alerts & Regeln", "🔔"}, {"targets", "Targets", "📡"},
	{"global", "Global & Weiteres", "⚙️"}, {"files", "YAML-Dateien", "📄"},
}

func (p *Page) Nav() any { return navItems }

func (s *Server) newPage(r *http.Request, view, title string) *Page {
	u := userFrom(r)
	_, err := exec.LookPath(s.cfg.PromtoolPath)
	return &Page{View: view, Title: title, User: u, IsAdmin: s.auth.IsAdmin(u), AuthMode: s.cfg.AuthMode,
		Settings: s.settings.Get(), Repo: s.repo.Status(), Drafts: s.drafts.Paths(u.Sub), Promtool: err == nil}
}

func (s *Server) render(w http.ResponseWriter, p *Page) {
	var buf bytes.Buffer
	view := p.View
	if !p.Repo.Ready && view != "settings" && view != "changes" {
		view = "not_ready"
	}
	if err := s.tmpl.t.ExecuteTemplate(&buf, view, p); err != nil {
		slog.Error("Template rendern", "template", view, "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p.Content = template.HTML(buf.String())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.tmpl.t.ExecuteTemplate(w, "layout", p); err != nil {
		slog.Error("Template rendern", "template", "layout", "err", err)
	}
}

func (s *Server) fragment(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("Template rendern", "template", name, "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// formError re-renders an editor in the side panel with an error message.
func (s *Server) formError(w http.ResponseWriter, name string, data any) {
	w.Header().Set("HX-Retarget", "#panel")
	w.Header().Set("HX-Reswap", "innerHTML")
	s.fragment(w, name, data)
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/jobs", http.StatusFound) })
	mux.HandleFunc("POST /sync", s.handleSync)

	mux.HandleFunc("GET /jobs", s.pageJobs)
	mux.HandleFunc("GET /jobs/edit", s.jobEdit)
	mux.HandleFunc("POST /jobs/save", s.jobSave)
	mux.HandleFunc("POST /jobs/delete", s.jobDelete)
	mux.HandleFunc("GET /jobs/row", s.jobRow)
	mux.HandleFunc("POST /jobs/snippet", s.jobSnippet)

	mux.HandleFunc("GET /rules", s.pageRules)
	mux.HandleFunc("GET /rules/edit", s.ruleEdit)
	mux.HandleFunc("POST /rules/save", s.ruleSave)
	mux.HandleFunc("POST /rules/delete", s.ruleDelete)
	mux.HandleFunc("GET /rules/group", s.groupEdit)
	mux.HandleFunc("POST /rules/group/save", s.groupSave)
	mux.HandleFunc("POST /rules/group/delete", s.groupDelete)
	mux.HandleFunc("POST /rules/file", s.ruleFileCreate)

	mux.HandleFunc("GET /targets", s.pageTargets)
	mux.HandleFunc("GET /targets/edit", s.sdEdit)
	mux.HandleFunc("POST /targets/save", s.sdSave)

	mux.HandleFunc("GET /global", s.pageGlobal)
	mux.HandleFunc("POST /global/save", s.globalSave)
	mux.HandleFunc("GET /global/section/new", s.sectionNew)
	mux.HandleFunc("POST /global/section/save", s.sectionSave)
	mux.HandleFunc("POST /global/section/delete", s.sectionDelete)

	mux.HandleFunc("GET /files", s.pageFiles)
	mux.HandleFunc("POST /files/save", s.fileSave)

	mux.HandleFunc("GET /changes", s.pageChanges)
	mux.HandleFunc("POST /changes/validate", s.changesValidate)
	mux.HandleFunc("POST /changes/commit", s.changesCommit)
	mux.HandleFunc("POST /changes/discard", s.changesDiscard)

	mux.HandleFunc("GET /history", s.pageHistory)

	mux.HandleFunc("GET /settings", s.pageSettings)
	mux.HandleFunc("POST /settings/save", s.settingsSave)
	mux.HandleFunc("POST /settings/test", s.settingsTest)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	if err := s.repo.Sync(r.Context()); err != nil {
		slog.Error("git sync fehlgeschlagen", "err", err)
	}
	w.Header().Set("HX-Refresh", "true")
}

func intParam(r *http.Request, name string) int {
	v := r.FormValue(name)
	if v == "" {
		return -1
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return -1
	}
	return i
}

type relabelRow struct {
	Prefix  string
	R       RelabelForm
	Actions []string
}

func (s *Server) jobRow(w http.ResponseWriter, r *http.Request) {
	id := newID()
	switch r.FormValue("kind") {
	case "static":
		s.fragment(w, "row_static", TargetGroupForm{ID: id, New: true})
	case "filesd":
		s.fragment(w, "row_filesd", FileSDForm{ID: id, New: true})
	case "relabel", "mrelabel":
		s.fragment(w, "row_relabel", relabelRow{Prefix: r.FormValue("kind"), R: RelabelForm{ID: id, Action: "replace"}, Actions: relabelActions})
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) jobSnippet(w http.ResponseWriter, r *http.Request) {
	text := r.FormValue("extra_yaml")
	for _, sn := range jobSnippets {
		if sn.Name == r.URL.Query().Get("name") {
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			text += sn.YAML
		}
	}
	s.fragment(w, "extra_yaml", text)
}

// ====================================================================== rules

type RuleRow struct {
	Index                     int
	Alert                     bool
	Name, Expr, For, Severity string
}

type GroupView struct {
	Index          int
	Name, Interval string
	Rules          []RuleRow
	Total          int
}

type RuleFileView struct {
	Path, Pattern string
	Exists        bool
	ParseError    string
	Groups        []GroupView
}

type RulesData struct {
	Files           []RuleFileView
	Alerts, Records int
	Query           string
	ConfigPath      string
	Problems        []string
}

func (s *Server) ruleGroups(uid, file string) (*yaml.Node, error) {
	doc, _, err := s.loadDoc(uid, file)
	if err != nil {
		return nil, err
	}
	return mapGet(docRoot(doc, yaml.MappingNode), "groups"), nil
}

func (s *Server) pageRules(w http.ResponseWriter, r *http.Request) { s.renderRules(w, r, "", "") }

func (s *Server) renderRules(w http.ResponseWriter, r *http.Request, flash, flashErr string) {
	u := userFrom(r)
	p := s.newPage(r, "rules", "Alerts & Regeln")
	p.Flash, p.FlashErr = flash, flashErr
	d := &RulesData{Query: strings.ToLower(strings.TrimSpace(r.FormValue("q"))), ConfigPath: p.Settings.ConfigPath}
	resolved := s.resolveFiles(u.Sub)
	d.Problems = resolved.Problems
	for _, rf := range resolved.Rules {
		fv := RuleFileView{Path: rf.Path, Pattern: rf.Pattern, Exists: rf.Exists}
		if rf.Exists {
			groups, err := s.ruleGroups(u.Sub, rf.Path)
			if err != nil {
				fv.ParseError = err.Error()
			} else if groups != nil {
				for gi, g := range groups.Content {
					gv := GroupView{Index: gi, Name: mapStr(g, "name"), Interval: mapStr(g, "interval")}
					if rs := mapGet(g, "rules"); rs != nil {
						gv.Total = len(rs.Content)
						for ri, rn := range rs.Content {
							row := RuleRow{Index: ri, Alert: mapGet(rn, "record") == nil, Expr: mapStr(rn, "expr"),
								For: mapStr(rn, "for"), Severity: mapStr(mapGet(rn, "labels"), "severity")}
							row.Name = mapStr(rn, "alert")
							if !row.Alert {
								row.Name = mapStr(rn, "record")
								d.Records++
							} else {
								d.Alerts++
							}
							if d.Query != "" && !strings.Contains(strings.ToLower(nodeYAML(rn)), d.Query) {
								continue
							}
							gv.Rules = append(gv.Rules, row)
						}
					}
					fv.Groups = append(fv.Groups, gv)
				}
			}
		}
		d.Files = append(d.Files, fv)
	}
	p.Data = d
	s.render(w, p)
}

func (s *Server) ruleEdit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	file, gi, ri := r.FormValue("file"), intParam(r, "g"), intParam(r, "i")
	groups, err := s.ruleGroups(u.Sub, file)
	if err != nil || groups == nil || gi < 0 || gi >= len(groups.Content) {
		http.Error(w, "Gruppe nicht gefunden", http.StatusNotFound)
		return
	}
	g := groups.Content[gi]
	f := &RuleForm{Kind: "alert", For: "5m", Severity: "warning"}
	if ri >= 0 {
		rs := mapGet(g, "rules")
		if rs == nil || ri >= len(rs.Content) {
			http.Error(w, "Regel nicht gefunden", http.StatusNotFound)
			return
		}
		f = ruleFormFromNode(rs.Content[ri])
		if r.FormValue("dup") != "" {
			ri = -1
			f.Name += "Copy"
		}
	}
	f.File, f.Group, f.Index, f.GroupName = file, gi, ri, mapStr(g, "name")
	s.fragment(w, "rule_edit", f)
}

func (s *Server) ruleSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	_ = r.ParseForm()
	f := ruleFormFromRequest(r)
	file, err := safeRepoPath(f.File)
	if err == nil {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			groups := mapGet(docRoot(doc, yaml.MappingNode), "groups")
			if groups == nil || f.Group < 0 || f.Group >= len(groups.Content) {
				return errors.New("Gruppe nicht gefunden")
			}
			g := groups.Content[f.Group]
			f.GroupName = mapStr(g, "name")
			n, err := f.toNode()
			if err != nil {
				return err
			}
			rs := mapGet(g, "rules")
			if rs == nil || rs.Kind != yaml.SequenceNode {
				mapSet(g, "rules", seqNode())
				rs = mapGet(g, "rules")
			}
			if f.Index >= 0 && f.Index < len(rs.Content) {
				mergeNode(rs.Content[f.Index], n)
			} else {
				rs.Content = append(rs.Content, n)
				rs.Style = 0
			}
			return nil
		})
	}
	if err != nil {
		f.Error = err.Error()
		s.formError(w, "rule_edit", f)
		return
	}
	kind := "Alert"
	if f.Kind == "record" {
		kind = "Recording Rule"
	}
	action := "geändert"
	if f.Index < 0 {
		action = "hinzugefügt"
	}
	s.drafts.AddLog(u.Sub, fmt.Sprintf("%s %s: %s", kind, action, f.Name))
	s.renderRules(w, r, fmt.Sprintf("%s „%s“ gespeichert – noch nicht committet", kind, f.Name), "")
}

func (s *Server) ruleDelete(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	file, gi, ri := r.FormValue("file"), intParam(r, "g"), intParam(r, "i")
	var name string
	file, err := safeRepoPath(file)
	if err == nil {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			groups := mapGet(docRoot(doc, yaml.MappingNode), "groups")
			if groups == nil || gi < 0 || gi >= len(groups.Content) {
				return errors.New("Gruppe nicht gefunden")
			}
			rs := mapGet(groups.Content[gi], "rules")
			if rs == nil || ri < 0 || ri >= len(rs.Content) {
				return errors.New("Regel nicht gefunden")
			}
			name = mapStr(rs.Content[ri], "alert") + mapStr(rs.Content[ri], "record")
			rs.Content = slices.Delete(rs.Content, ri, ri+1)
			if len(rs.Content) == 0 {
				rs.Style = yaml.FlowStyle
			}
			return nil
		})
	}
	if err != nil {
		s.renderRules(w, r, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Regel gelöscht: "+name)
	s.renderRules(w, r, "Regel „"+name+"“ gelöscht – noch nicht committet", "")
}

type GroupForm struct {
	File                  string
	Index                 int
	Name, Interval, Limit string
	Error                 string
}

func (s *Server) groupEdit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	f := &GroupForm{File: r.FormValue("file"), Index: intParam(r, "g")}
	if f.Index >= 0 {
		groups, err := s.ruleGroups(u.Sub, f.File)
		if err != nil || groups == nil || f.Index >= len(groups.Content) {
			http.Error(w, "Gruppe nicht gefunden", http.StatusNotFound)
			return
		}
		g := groups.Content[f.Index]
		f.Name, f.Interval, f.Limit = mapStr(g, "name"), mapStr(g, "interval"), mapStr(g, "limit")
	}
	s.fragment(w, "group_edit", f)
}

func (s *Server) groupSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	f := &GroupForm{File: r.FormValue("file"), Index: intParam(r, "index"), Name: field(r, "name"),
		Interval: field(r, "interval"), Limit: field(r, "limit")}
	file, err := safeRepoPath(f.File)
	if err == nil && f.Name == "" {
		err = errors.New("Gruppenname fehlt")
	}
	if err == nil {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			root := docRoot(doc, yaml.MappingNode)
			groups := mapGet(root, "groups")
			if groups == nil || groups.Kind != yaml.SequenceNode {
				mapSet(root, "groups", seqNode())
				groups = mapGet(root, "groups")
			}
			for i, g := range groups.Content {
				if i != f.Index && mapStr(g, "name") == f.Name {
					return fmt.Errorf("Gruppe %q existiert in dieser Datei bereits", f.Name)
				}
			}
			limit, err := intNode(f.Limit, "limit")
			if err != nil {
				return err
			}
			var g *yaml.Node
			if f.Index >= 0 && f.Index < len(groups.Content) {
				g = groups.Content[f.Index]
			} else {
				g = mapNode()
				put(g, "name", scalarNode(f.Name))
				groups.Content = append(groups.Content, g)
				groups.Style = 0
			}
			mapSet(g, "name", scalarNode(f.Name))
			if f.Interval != "" {
				mapSet(g, "interval", scalarNode(f.Interval))
			} else {
				mapSet(g, "interval", nullNode())
			}
			if limit != nil {
				mapSet(g, "limit", limit)
			} else {
				mapSet(g, "limit", nullNode())
			}
			if mapGet(g, "rules") == nil {
				rs := seqNode()
				rs.Style = yaml.FlowStyle
				mapSet(g, "rules", rs)
			}
			return nil
		})
	}
	if err != nil {
		f.Error = err.Error()
		s.formError(w, "group_edit", f)
		return
	}
	s.drafts.AddLog(u.Sub, "Regelgruppe gespeichert: "+f.Name)
	s.renderRules(w, r, "Gruppe „"+f.Name+"“ gespeichert – noch nicht committet", "")
}

func (s *Server) groupDelete(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	gi := intParam(r, "g")
	var name string
	file, err := safeRepoPath(r.FormValue("file"))
	if err == nil {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			groups := mapGet(docRoot(doc, yaml.MappingNode), "groups")
			if groups == nil || gi < 0 || gi >= len(groups.Content) {
				return errors.New("Gruppe nicht gefunden")
			}
			name = mapStr(groups.Content[gi], "name")
			groups.Content = slices.Delete(groups.Content, gi, gi+1)
			if len(groups.Content) == 0 {
				groups.Style = yaml.FlowStyle
			}
			return nil
		})
	}
	if err != nil {
		s.renderRules(w, r, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Regelgruppe gelöscht: "+name)
	s.renderRules(w, r, "Gruppe „"+name+"“ gelöscht – noch nicht committet", "")
}

func (s *Server) ruleFileCreate(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	name := strings.TrimSpace(r.Header.Get("HX-Prompt"))
	if name == "" {
		s.renderRules(w, r, "", "Kein Dateiname angegeben")
		return
	}
	p, err := s.createRuleFile(u.Sub, name)
	if err != nil {
		s.renderRules(w, r, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Regeldatei angelegt: "+p)
	s.renderRules(w, r, "Regeldatei "+p+" angelegt und in rule_files eingetragen", "")
}

// ==================================================================== targets

type SDView struct {
	Path, Pattern string
	Exists        bool
	ParseError    string
	Groups        []struct {
		Targets []string
		Labels  string
	}
	UsedBy []string
}

type TargetsData struct {
	Open  string // file whose editor opens on load
	Files []SDView
	Jobs  []JobRow
}

func (s *Server) pageTargets(w http.ResponseWriter, r *http.Request) { s.renderTargets(w, r, "") }

func (s *Server) renderTargets(w http.ResponseWriter, r *http.Request, flash string) {
	u := userFrom(r)
	p := s.newPage(r, "targets", "Targets")
	p.Flash = flash
	d := &TargetsData{}
	if o, err := safeRepoPath(r.URL.Query().Get("open")); err == nil {
		d.Open = o
	}
	st := s.settings.Get()
	sd := s.resolveFiles(u.Sub).SD
	jobs, _ := s.loadJobs(u.Sub)
	for _, f := range sd {
		v := SDView{Path: f.Path, Pattern: f.Pattern, Exists: f.Exists}
		if f.Exists {
			doc, _, err := s.loadDoc(u.Sub, f.Path)
			if err != nil {
				v.ParseError = err.Error()
			} else if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.SequenceNode {
				for _, g := range doc.Content[0].Content {
					v.Groups = append(v.Groups, struct {
						Targets []string
						Labels  string
					}{mapList(g, "targets"), strings.TrimSpace(strings.ReplaceAll(kvText(mapGet(g, "labels")), "\n", "  "))})
				}
			}
		}
		// which jobs use this file (paths are relative to the job's file)
		for _, j := range jobs {
			name := mapStr(j.Node, "job_name")
			if fsd := mapGet(j.Node, "file_sd_configs"); fsd != nil && !slices.Contains(v.UsedBy, name) {
				for _, c := range fsd.Content {
					if slices.ContainsFunc(mapList(c, "files"), func(raw string) bool {
						rp, ok := toRepoPattern(st, path.Dir(j.File), raw)
						return ok && rp == f.Repo
					}) {
						v.UsedBy = append(v.UsedBy, name)
						break
					}
				}
			}
		}
		d.Files = append(d.Files, v)
	}
	for _, j := range jobs {
		row := JobRow{File: j.File, Index: j.Index, Name: mapStr(j.Node, "job_name")}
		if st := mapGet(j.Node, "static_configs"); st != nil {
			for _, g := range st.Content {
				row.Targets = append(row.Targets, mapList(g, "targets")...)
			}
		}
		if len(row.Targets) > 0 {
			d.Jobs = append(d.Jobs, row)
		}
	}
	p.Data = d
	s.render(w, p)
}

func (s *Server) sdEdit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	file, err := safeRepoPath(r.FormValue("file"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	doc, _, err := s.loadDoc(u.Sub, file)
	var root *yaml.Node
	if err == nil && len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	f := sdFormFromNode(file, root)
	if err != nil {
		f.Error = err.Error()
	}
	s.fragment(w, "sd_edit", f)
}

func (s *Server) sdSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	_ = r.ParseForm()
	f := sdFormFromRequest(r)
	file, err := safeRepoPath(f.File)
	if err == nil {
		err = s.editDoc(u.Sub, file, func(doc *yaml.Node) error {
			n, err := f.toNode()
			if err != nil {
				return err
			}
			root := docRoot(doc, yaml.SequenceNode)
			if root.Kind != yaml.SequenceNode {
				doc.Content[0] = n
				return nil
			}
			mergeNode(root, n)
			return nil
		})
	}
	if err != nil {
		f.Error = err.Error()
		s.formError(w, "sd_edit", f)
		return
	}
	s.drafts.AddLog(u.Sub, "Targets geändert: "+path.Base(file))
	s.renderTargets(w, r, "Targets in "+file+" gespeichert – noch nicht committet")
}

// ===================================================================== global

func (s *Server) pageGlobal(w http.ResponseWriter, r *http.Request) {
	s.renderGlobal(w, r, nil, "", "")
}

func (s *Server) renderGlobal(w http.ResponseWriter, r *http.Request, f *GlobalForm, flash, flashErr string) {
	u := userFrom(r)
	p := s.newPage(r, "global", "Global & Weiteres")
	p.Flash, p.FlashErr = flash, flashErr
	if f == nil {
		root, _, err := s.configRoot(u.Sub)
		if err != nil {
			f = &GlobalForm{Error: err.Error()}
		} else {
			f = globalFormFromDoc(root)
		}
	}
	p.Data = f
	s.render(w, p)
}

func (s *Server) globalSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	f := &GlobalForm{ScrapeInterval: field(r, "scrape_interval"), ScrapeTimeout: field(r, "scrape_timeout"),
		EvaluationInterval: field(r, "evaluation_interval"), ExternalLabels: r.FormValue("external_labels"),
		ExtraYAML: r.FormValue("extra_yaml"), RuleFiles: r.FormValue("rule_files")}
	err := s.editDoc(u.Sub, s.settings.Get().ConfigPath, func(doc *yaml.Node) error {
		root := docRoot(doc, yaml.MappingNode)
		g := mapNode()
		putStr(g, "scrape_interval", f.ScrapeInterval)
		putStr(g, "scrape_timeout", f.ScrapeTimeout)
		putStr(g, "evaluation_interval", f.EvaluationInterval)
		el, err := parseKV(f.ExternalLabels, "external_labels")
		if err != nil {
			return err
		}
		put(g, "external_labels", el)
		extra, err := parseYAMLMapping(f.ExtraYAML, "Weitere globale Parameter")
		if err != nil {
			return err
		}
		g.Content = append(g.Content, extra.Content...)
		mapSet(root, "global", g)
		if rf := splitItems(f.RuleFiles); len(rf) > 0 {
			mapSet(root, "rule_files", strSeq(rf))
		} else {
			mapSet(root, "rule_files", nullNode())
		}
		return nil
	})
	if err != nil {
		// keep what the user typed
		cur := globalFormFromDoc(nil)
		if root, _, e := s.configRoot(u.Sub); e == nil {
			cur = globalFormFromDoc(root)
		}
		f.Sections, f.AddableSections = cur.Sections, cur.AddableSections
		s.renderGlobal(w, r, f, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Globale Einstellungen geändert")
	s.renderGlobal(w, r, nil, "Globale Einstellungen gespeichert – noch nicht committet", "")
}

func (s *Server) sectionNew(w http.ResponseWriter, r *http.Request) {
	key := r.FormValue("key")
	if _, ok := sectionTemplates[key]; !ok {
		http.Error(w, "unbekannter Bereich", http.StatusBadRequest)
		return
	}
	s.fragment(w, "section", Section{Key: key, YAML: sectionTemplates[key]})
}

func (s *Server) sectionSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	key := field(r, "key")
	err := s.editDoc(u.Sub, s.settings.Get().ConfigPath, func(doc *yaml.Node) error {
		if key == "" || key == "global" || key == "scrape_configs" || key == "rule_files" {
			return errors.New("ungültiger Bereich")
		}
		n, err := parseYAMLValue(r.FormValue("yaml"))
		if err != nil {
			return fmt.Errorf("YAML-Fehler in %s: %w", key, err)
		}
		if n == nil {
			return fmt.Errorf("%s ist leer – zum Entfernen bitte „Entfernen“ verwenden", key)
		}
		mapReplace(docRoot(doc, yaml.MappingNode), key, n)
		return nil
	})
	if err != nil {
		s.renderGlobal(w, r, nil, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Bereich "+key+" geändert")
	s.renderGlobal(w, r, nil, key+" gespeichert – noch nicht committet", "")
}

func (s *Server) sectionDelete(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	key := r.FormValue("key")
	err := s.editDoc(u.Sub, s.settings.Get().ConfigPath, func(doc *yaml.Node) error {
		mapSet(docRoot(doc, yaml.MappingNode), key, nullNode())
		return nil
	})
	if err != nil {
		s.renderGlobal(w, r, nil, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Bereich "+key+" entfernt")
	s.renderGlobal(w, r, nil, key+" entfernt – noch nicht committet", "")
}

// ====================================================================== files

type FilesData struct {
	Files      []string
	Other      []string // further YAML/JSON files in the repo
	Open       string
	Content    string
	Exists     bool
	ParseError string
}

func (s *Server) pageFiles(w http.ResponseWriter, r *http.Request) {
	file := r.FormValue("file")
	// older links encoded the path twice (alerts%252Fx.yml)
	if u, err := url.QueryUnescape(file); err == nil && strings.Contains(file, "%") {
		file = u
	}
	s.renderFiles(w, r, file, nil, "", "")
}

func (s *Server) renderFiles(w http.ResponseWriter, r *http.Request, file string, content *string, flash, flashErr string) {
	u := userFrom(r)
	p := s.newPage(r, "files", "YAML-Dateien")
	p.Flash, p.FlashErr = flash, flashErr
	d := &FilesData{Files: []string{p.Settings.ConfigPath}}
	rf := s.resolveFiles(u.Sub)
	for _, f := range slices.Concat(rf.Rules, rf.Scrape, rf.SD) {
		if !slices.Contains(d.Files, f.Path) {
			d.Files = append(d.Files, f.Path)
		}
	}
	for _, f := range p.Drafts {
		if !slices.Contains(d.Files, f) {
			d.Files = append(d.Files, f)
		}
	}
	for _, f := range s.repo.ListFiles() {
		if _, err := safeRepoPath(f); err == nil && !slices.Contains(d.Files, f) {
			d.Other = append(d.Other, f)
		}
	}
	slices.Sort(d.Other)
	if file != "" {
		if f, err := safeRepoPath(file); err != nil {
			p.FlashErr = err.Error()
		} else {
			d.Open = f
			b, exists, _, _ := s.effective(u.Sub, f)
			d.Exists = exists
			if content != nil {
				d.Content = *content
			} else {
				d.Content = string(b)
			}
			var n yaml.Node
			if err := yaml.Unmarshal([]byte(d.Content), &n); err != nil {
				d.ParseError = err.Error()
			}
		}
	}
	p.Data = d
	s.render(w, p)
}

func (s *Server) fileSave(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	content := strings.ReplaceAll(r.FormValue("content"), "\r\n", "\n")
	file, err := safeRepoPath(r.FormValue("file"))
	if err == nil {
		var n yaml.Node
		if e := yaml.Unmarshal([]byte(content), &n); e != nil {
			err = fmt.Errorf("YAML-Fehler: %w", e)
		}
	}
	if err == nil {
		err = s.storeDraft(u.Sub, file, []byte(content))
	}
	if err != nil {
		s.renderFiles(w, r, r.FormValue("file"), &content, "", err.Error())
		return
	}
	s.drafts.AddLog(u.Sub, "Datei bearbeitet: "+file)
	s.renderFiles(w, r, file, nil, file+" gespeichert – noch nicht committet", "")
}

// ==================================================================== changes

type ChangesData struct {
	Entries []DraftEntry
	Message string
	// without login the author is entered in the commit form
	AskAuthor               bool
	AuthorName, AuthorEmail string
	Prefix, Signature       string // preview of what is added to the message
	Validation              *ValidationResult
	Result                  *CommitResult
}

func (s *Server) pageChanges(w http.ResponseWriter, r *http.Request) {
	s.renderChanges(w, r, &ChangesData{}, "", "")
}

func (s *Server) renderChanges(w http.ResponseWriter, r *http.Request, d *ChangesData, flash, flashErr string) {
	u := userFrom(r)
	p := s.newPage(r, "changes", "Änderungen")
	p.Flash, p.FlashErr = flash, flashErr
	d.Entries = s.draftEntries(u.Sub)
	if d.Message == "" {
		d.Message = s.defaultCommitMessage(u.Sub)
	}
	d.AskAuthor = s.cfg.AuthMode == "none"
	name, email := u.Name, u.Email
	if d.AskAuthor {
		if d.AuthorName == "" && d.AuthorEmail == "" {
			d.AuthorName, d.AuthorEmail = cookieAuthor(r)
		}
		name, email = cmpOr(d.AuthorName, "<dein Name>"), d.AuthorEmail
	}
	d.Prefix = s.cfg.CommitPrefix
	d.Signature = commitSignature(name, email, s.commitVia())
	p.Data = d
	s.render(w, p)
}

func (s *Server) changesValidate(w http.ResponseWriter, r *http.Request) {
	res, err := s.validate(r.Context(), userFrom(r).Sub)
	if err != nil {
		res = &ValidationResult{Output: err.Error()}
	}
	s.fragment(w, "validation", res)
}

const authorCookie = "promgui_author"

// formAuthor returns the user with the name/email from the commit form when
// there is no login; both are remembered in a cookie for the next commit.
func (s *Server) formAuthor(w http.ResponseWriter, r *http.Request, u *User) (*User, error) {
	if s.cfg.AuthMode != "none" {
		return u, nil
	}
	name := strings.TrimSpace(r.FormValue("author_name"))
	email := strings.TrimSpace(r.FormValue("author_email"))
	if name == "" {
		return u, errors.New("Bitte deinen Namen angeben – er steht als Autor und Signatur im Commit")
	}
	if email != "" && !strings.Contains(email, "@") {
		return u, errors.New("Die E-Mail-Adresse ist ungültig")
	}
	http.SetCookie(w, &http.Cookie{Name: authorCookie, Value: url.QueryEscape(name + "\n" + email), Path: "/",
		MaxAge: 365 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	c := *u
	c.Name, c.Email = name, email
	return &c, nil
}

func cookieAuthor(r *http.Request) (name, email string) {
	if c, err := r.Cookie(authorCookie); err == nil {
		if v, err := url.QueryUnescape(c.Value); err == nil {
			name, email, _ = strings.Cut(v, "\n")
		}
	}
	return name, email
}

func (s *Server) changesCommit(w http.ResponseWriter, r *http.Request) {
	msg := strings.ReplaceAll(r.FormValue("message"), "\r\n", "\n")
	u, err := s.formAuthor(w, r, userFrom(r))
	var res *CommitResult
	var val *ValidationResult
	if err == nil {
		res, val, err = s.commitDrafts(r.Context(), u, msg)
	}
	d := &ChangesData{Validation: val, AuthorName: u.Name, AuthorEmail: u.Email}
	if s.cfg.AuthMode == "none" {
		d.AuthorName, d.AuthorEmail = strings.TrimSpace(r.FormValue("author_name")), strings.TrimSpace(r.FormValue("author_email"))
	}
	if err != nil {
		d.Message = msg
		s.renderChanges(w, r, d, "", err.Error())
		return
	}
	d.Result = res
	flash := "Commit gepusht"
	if res.PRURL != "" {
		flash = "Pull Request erstellt"
	}
	s.renderChanges(w, r, d, flash, "")
}

func (s *Server) changesDiscard(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	file := r.FormValue("file")
	s.drafts.Discard(u.Sub, file)
	msg := "Alle Änderungen verworfen"
	if file != "" {
		msg = "Änderungen an " + file + " verworfen"
	}
	s.renderChanges(w, r, &ChangesData{}, msg, "")
}

// ==================================================================== history

type HistoryData struct {
	Commits []CommitInfo
	File    string
	Files   []string
	Error   string
}

func (s *Server) pageHistory(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	p := s.newPage(r, "history", "Historie")
	d := &HistoryData{File: r.FormValue("file"), Files: []string{p.Settings.ConfigPath}}
	rf := s.resolveFiles(u.Sub)
	for _, f := range slices.Concat(rf.Rules, rf.Scrape, rf.SD) {
		if f.Exists && !slices.Contains(d.Files, f.Path) {
			d.Files = append(d.Files, f.Path)
		}
	}
	file := ""
	if d.File != "" {
		var err error
		if file, err = safeRepoPath(d.File); err != nil {
			d.Error = err.Error()
		}
	}
	if d.Error == "" && p.Repo.Ready {
		c, err := s.repo.Log(r.Context(), 100, file)
		if err != nil {
			d.Error = err.Error()
		}
		d.Commits = c
	}
	p.Data = d
	s.render(w, p)
}

// =================================================================== settings

type SettingsData struct {
	S           Settings
	Test        string
	TestOK      bool
	AdminUsers  []string
	AdminGroups []string
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, st *Settings, flash, flashErr string) {
	p := s.newPage(r, "settings", "Git-Anbindung")
	p.Flash, p.FlashErr = flash, flashErr
	d := &SettingsData{S: p.Settings, AdminUsers: s.cfg.AdminUsers, AdminGroups: s.cfg.AdminGroups}
	if st != nil {
		d.S = *st
	}
	d.S.Token = "" // never send the token to the browser
	p.Data = d
	s.render(w, p)
}

func (s *Server) pageSettings(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, nil, "", "")
}

func (s *Server) settingsFromForm(r *http.Request) (Settings, error) {
	cur := s.settings.Get()
	in := Settings{RepoURL: field(r, "repoUrl"), Branch: field(r, "branch"), Username: field(r, "username"),
		Token: field(r, "token"), ConfigPath: field(r, "configPath"), MountPath: field(r, "mountPath"),
		CommitMode: field(r, "commitMode"), GiteaURL: field(r, "giteaUrl"), BotName: field(r, "botName"),
		BotEmail: field(r, "botEmail")}
	if in.Token == "" {
		in.Token = cur.Token // empty = keep existing token
	}
	if in.CommitMode != "pr" {
		in.CommitMode = "direct"
	}
	if in.Branch == "" {
		in.Branch = "main"
	}
	if in.ConfigPath == "" {
		in.ConfigPath = "prometheus.yml"
	}
	if in.BotName == "" {
		in.BotName = cur.BotName
	}
	if in.BotEmail == "" {
		in.BotEmail = cur.BotEmail
	}
	if in.RepoURL == "" {
		return in, errors.New("Repository-URL fehlt")
	}
	_, err := safeRepoPath(in.ConfigPath)
	return in, err
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	if !s.auth.IsAdmin(userFrom(r)) {
		s.renderSettings(w, r, nil, "", "Nur Administratoren dürfen die Git-Anbindung ändern")
		return
	}
	in, err := s.settingsFromForm(r)
	if err == nil {
		err = s.settings.Save(in)
	}
	if err != nil {
		s.renderSettings(w, r, &in, "", err.Error())
		return
	}
	if err := s.repo.Sync(r.Context()); err != nil {
		s.renderSettings(w, r, nil, "", "Gespeichert, aber Synchronisierung fehlgeschlagen: "+err.Error())
		return
	}
	s.renderSettings(w, r, nil, "Einstellungen gespeichert, Repository synchronisiert", "")
}

func (s *Server) settingsTest(w http.ResponseWriter, r *http.Request) {
	d := &SettingsData{}
	if !s.auth.IsAdmin(userFrom(r)) {
		d.Test = "Nur Administratoren dürfen die Verbindung testen"
	} else if in, err := s.settingsFromForm(r); err != nil {
		d.Test = err.Error()
	} else if sha, err := s.repo.TestConnection(r.Context(), in); err != nil {
		d.Test = err.Error()
	} else {
		d.Test, d.TestOK = "Verbindung OK – Branch "+in.Branch+" steht auf "+sha[:10], true
	}
	s.fragment(w, "settings_test", d)
}
