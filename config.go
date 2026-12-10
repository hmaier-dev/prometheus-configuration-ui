package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AppConfig holds settings that come only from the environment (infrastructure).
type AppConfig struct {
	ListenAddr       string
	DataDir          string
	BaseURL          string
	AuthMode         string // oidc | proxy | none
	CommitPrefix     string // in front of every commit subject; "-" = none
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCScopes       []string
	OIDCGroupsClaim  string
	SessionSecret    string
	AdminUsers       []string
	AdminGroups      []string
	PromtoolPath     string
	SyncInterval     time.Duration
	DevUserName      string
	DevUserEmail     string
	ProxyUserHeader  string
	ProxyEmailHeader string
	ProxyGroupHeader string
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadAppConfig() AppConfig {
	sync, err := time.ParseDuration(env("SYNC_INTERVAL", "60s"))
	if err != nil {
		sync = time.Minute
	}
	return AppConfig{
		ListenAddr:       env("LISTEN_ADDR", ":8080"),
		DataDir:          env("DATA_DIR", "/data"),
		BaseURL:          strings.TrimSuffix(env("BASE_URL", "http://localhost:8080"), "/"),
		AuthMode:         strings.ToLower(env("AUTH_MODE", "none")),
		CommitPrefix:     strings.TrimPrefix(env("COMMIT_PREFIX", "[Config UI]"), "-"),
		OIDCIssuer:       env("OIDC_ISSUER", ""),
		OIDCClientID:     env("OIDC_CLIENT_ID", ""),
		OIDCClientSecret: env("OIDC_CLIENT_SECRET", ""),
		OIDCScopes:       splitList(env("OIDC_SCOPES", "openid,profile,email,groups")),
		OIDCGroupsClaim:  env("OIDC_GROUPS_CLAIM", "groups"),
		SessionSecret:    env("SESSION_SECRET", ""),
		AdminUsers:       splitList(env("ADMIN_USERS", "")),
		AdminGroups:      splitList(env("ADMIN_GROUPS", "")),
		PromtoolPath:     env("PROMTOOL_PATH", "promtool"),
		SyncInterval:     sync,
		DevUserName:      env("DEV_USER_NAME", "Prometheus Config UI"),
		DevUserEmail:     env("DEV_USER_EMAIL", "promgui@localhost"),
		ProxyUserHeader:  env("PROXY_USER_HEADER", "X-Forwarded-Preferred-Username"),
		ProxyEmailHeader: env("PROXY_EMAIL_HEADER", "X-Forwarded-Email"),
		ProxyGroupHeader: env("PROXY_GROUPS_HEADER", "X-Forwarded-Groups"),
	}
}

// Settings are the git connection settings. They can be changed in the UI
// (persisted in DATA_DIR/settings.json); environment variables are the defaults.
type Settings struct {
	RepoURL    string `json:"repoUrl"`
	Branch     string `json:"branch"`
	Username   string `json:"username"`
	Token      string `json:"token,omitempty"`
	ConfigPath string `json:"configPath"`
	MountPath  string `json:"mountPath"`
	CommitMode string `json:"commitMode"` // direct | pr
	GiteaURL   string `json:"giteaUrl"`
	BotName    string `json:"botName"`
	BotEmail   string `json:"botEmail"`
}

// Public returns a copy that is safe to send to the browser.
func (s Settings) Public() map[string]any {
	return map[string]any{
		"repoUrl":    s.RepoURL,
		"branch":     s.Branch,
		"username":   s.Username,
		"tokenSet":   s.Token != "",
		"configPath": s.ConfigPath,
		"mountPath":  s.MountPath,
		"commitMode": s.CommitMode,
		"giteaUrl":   s.GiteaURL,
		"botName":    s.BotName,
		"botEmail":   s.BotEmail,
	}
}

func (s Settings) Configured() bool { return s.RepoURL != "" && s.Branch != "" }

type SettingsStore struct {
	mu   sync.RWMutex
	path string
	s    Settings
}

func defaultSettings() Settings {
	return Settings{
		RepoURL:    env("GIT_REPO_URL", ""),
		Branch:     env("GIT_BRANCH", "main"),
		Username:   env("GIT_USERNAME", "promgui"),
		Token:      env("GIT_TOKEN", ""),
		ConfigPath: env("PROM_CONFIG_PATH", "prometheus.yml"),
		MountPath:  env("PROM_MOUNT_PATH", "/etc/prometheus"),
		CommitMode: env("COMMIT_MODE", "direct"),
		GiteaURL:   env("GITEA_URL", ""),
		BotName:    env("GIT_BOT_NAME", "Prometheus Config UI"),
		BotEmail:   env("GIT_BOT_EMAIL", "promgui@localhost"),
	}
}

func NewSettingsStore(dataDir string) *SettingsStore {
	st := &SettingsStore{path: filepath.Join(dataDir, "settings.json"), s: defaultSettings()}
	if b, err := os.ReadFile(st.path); err == nil {
		var saved Settings
		if json.Unmarshal(b, &saved) == nil {
			st.s = mergeSettings(st.s, saved)
		}
	}
	return st
}

// mergeSettings overlays non-empty fields of b over a.
func mergeSettings(a, b Settings) Settings {
	pick := func(x, y string) string {
		if y != "" {
			return y
		}
		return x
	}
	return Settings{
		RepoURL:    pick(a.RepoURL, b.RepoURL),
		Branch:     pick(a.Branch, b.Branch),
		Username:   pick(a.Username, b.Username),
		Token:      pick(a.Token, b.Token),
		ConfigPath: pick(a.ConfigPath, b.ConfigPath),
		MountPath:  pick(a.MountPath, b.MountPath),
		CommitMode: pick(a.CommitMode, b.CommitMode),
		GiteaURL:   pick(a.GiteaURL, b.GiteaURL),
		BotName:    pick(a.BotName, b.BotName),
		BotEmail:   pick(a.BotEmail, b.BotEmail),
	}
}

func (st *SettingsStore) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.s
}

func (st *SettingsStore) Save(s Settings) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(st.path, b, 0o600); err != nil {
		return err
	}
	st.s = s
	return nil
}
