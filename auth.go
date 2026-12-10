package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type User struct {
	Sub      string   `json:"sub"`
	Name     string   `json:"name"`
	Username string   `json:"username"`
	Email    string   `json:"email"`
	Groups   []string `json:"groups,omitempty"`
	Exp      int64    `json:"exp"`
}

type ctxKey struct{}

func userFrom(r *http.Request) *User {
	u, _ := r.Context().Value(ctxKey{}).(*User)
	return u
}

type Auth struct {
	cfg    AppConfig
	key    []byte
	secure bool

	mu       sync.Mutex
	provider *oidc.Provider
	// last failed discovery, answered from cache for a short while
	provErr   error
	provErrAt time.Time
	oauth     oauth2.Config
}

const sessionCookie = "promgui_session"
const loginCookie = "promgui_login"

func NewAuth(cfg AppConfig) (*Auth, error) {
	a := &Auth{cfg: cfg, secure: strings.HasPrefix(cfg.BaseURL, "https://")}
	if cfg.SessionSecret != "" {
		a.key = []byte(cfg.SessionSecret)
	} else {
		// persist a random key so sessions survive restarts
		kp := filepath.Join(cfg.DataDir, "session.key")
		if b, err := os.ReadFile(kp); err == nil && len(b) >= 32 {
			a.key = b
		} else {
			a.key = make([]byte, 32)
			_, _ = rand.Read(a.key)
			_ = os.MkdirAll(cfg.DataDir, 0o700)
			_ = os.WriteFile(kp, a.key, 0o600)
		}
	}
	switch cfg.AuthMode {
	case "oidc":
		if cfg.OIDCIssuer == "" || cfg.OIDCClientID == "" {
			return nil, errors.New("AUTH_MODE=oidc benötigt OIDC_ISSUER und OIDC_CLIENT_ID")
		}
	case "proxy":
	case "none":
		slog.Warn("Login ausgeschaltet (AUTH_MODE=none): jeder mit Zugriff auf die UI kann committen, der Name für den Commit wird im Formular abgefragt", "user", cfg.DevUserName, "email", cfg.DevUserEmail)
	default:
		return nil, fmt.Errorf("unbekannter AUTH_MODE %q (oidc|proxy|none)", cfg.AuthMode)
	}
	return a, nil
}

func (a *Auth) IsAdmin(u *User) bool {
	if a.cfg.AuthMode == "none" || (len(a.cfg.AdminUsers) == 0 && len(a.cfg.AdminGroups) == 0) {
		return true
	}
	if slices.Contains(a.cfg.AdminUsers, u.Username) || slices.Contains(a.cfg.AdminUsers, u.Email) {
		return true
	}
	for _, g := range u.Groups {
		if slices.Contains(a.cfg.AdminGroups, g) {
			return true
		}
	}
	return false
}

// --- signed cookies ---

func (a *Auth) sign(v any) string {
	b, _ := json.Marshal(v)
	p := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *Auth) verify(s string, v any) bool {
	p, sig, ok := strings.Cut(s, ".")
	if !ok {
		return false
	}
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(p))
	want := base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(p)
	return err == nil && json.Unmarshal(b, v) == nil
}

func (a *Auth) setCookie(w http.ResponseWriter, name, val string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode})
}

// CurrentUser returns the logged-in user or nil.
func (a *Auth) CurrentUser(r *http.Request) *User {
	switch a.cfg.AuthMode {
	case "none":
		return &User{Sub: "dev", Name: a.cfg.DevUserName, Username: "dev", Email: a.cfg.DevUserEmail}
	case "proxy":
		name := r.Header.Get(a.cfg.ProxyUserHeader)
		if name == "" {
			return nil
		}
		return &User{Sub: name, Name: name, Username: name, Email: r.Header.Get(a.cfg.ProxyEmailHeader),
			Groups: splitList(r.Header.Get(a.cfg.ProxyGroupHeader))}
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	var u User
	if !a.verify(c.Value, &u) || u.Exp < time.Now().Unix() {
		return nil
	}
	return &u
}

// Middleware protects everything except /auth/* and static assets.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/") || strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		u := a.CurrentUser(r)
		if u == nil {
			if r.Header.Get("HX-Request") == "true" {
				// htmx cannot follow a redirect to the identity provider: reload the page instead
				w.Header().Set("HX-Redirect", "/auth/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if a.cfg.AuthMode == "proxy" {
				http.Error(w, "Kein Benutzer-Header vom Auth-Proxy erhalten ("+a.cfg.ProxyUserHeader+")", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/auth/login", http.StatusFound)
			return
		}
		// CSRF protection: state-changing requests must come from htmx. Browsers do not
		// send custom headers cross-site without a CORS preflight, which we never allow.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("HX-Request") != "true" {
			http.Error(w, "CSRF-Schutz: Anfrage ohne HX-Request-Header abgelehnt", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

// --- OIDC ---

// oidcTimeout bounds every request to the identity provider. Without it an
// unreachable issuer would let the login (and every login after it) hang.
const oidcTimeout = 10 * time.Second

var oidcHTTP = &http.Client{Timeout: oidcTimeout}

// oidcCtx makes go-oidc and oauth2 use the client with timeout.
func oidcCtx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, oidcHTTP)
}

func (a *Auth) oidcProvider(ctx context.Context) (*oidc.Provider, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provider != nil {
		return a.provider, nil
	}
	if a.provErr != nil && time.Since(a.provErrAt) < 30*time.Second {
		return nil, a.provErr
	}
	p, err := oidc.NewProvider(oidcCtx(ctx), a.cfg.OIDCIssuer)
	if err != nil {
		a.provErr, a.provErrAt = err, time.Now()
		slog.Error("OIDC-Provider nicht erreichbar", "issuer", a.cfg.OIDCIssuer,
			"discovery", strings.TrimSuffix(a.cfg.OIDCIssuer, "/")+"/.well-known/openid-configuration", "err", err)
		return nil, err
	}
	slog.Info("OIDC-Provider gefunden", "issuer", a.cfg.OIDCIssuer, "redirect_url", a.cfg.BaseURL+"/auth/callback")
	a.provider = p
	a.oauth = oauth2.Config{
		ClientID:     a.cfg.OIDCClientID,
		ClientSecret: a.cfg.OIDCClientSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  a.cfg.BaseURL + "/auth/callback",
		Scopes:       a.cfg.OIDCScopes,
	}
	return p, nil
}

type loginState struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Exp      int64  `json:"e"`
}

func randString() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (a *Auth) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if a.cfg.AuthMode != "oidc" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if _, err := a.oidcProvider(r.Context()); err != nil {
		http.Error(w, "OIDC-Provider nicht erreichbar: "+err.Error()+"\n\n"+
			"Geprüft wird "+strings.TrimSuffix(a.cfg.OIDCIssuer, "/")+"/.well-known/openid-configuration (OIDC_ISSUER). "+
			"Bei Authentik lautet der Issuer https://<host>/application/o/<slug>/. "+
			"Der Container muss diese Adresse selbst erreichen können.", http.StatusBadGateway)
		return
	}
	ls := loginState{State: randString(), Nonce: randString(), Verifier: oauth2.GenerateVerifier(), Exp: time.Now().Add(10 * time.Minute).Unix()}
	a.setCookie(w, loginCookie, a.sign(ls), 600)
	http.Redirect(w, r, a.oauth.AuthCodeURL(ls.State, oidc.Nonce(ls.Nonce), oauth2.S256ChallengeOption(ls.Verifier)), http.StatusFound)
}

func (a *Auth) HandleCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string, err error) {
		slog.Warn("Login fehlgeschlagen", "reason", msg, "err", err)
		text := "Anmeldung fehlgeschlagen: " + msg
		if err != nil {
			text += "\n\nDetails: " + err.Error()
		}
		if hint := oidcHint(err); hint != "" {
			text += "\n\nLösung: " + hint
		}
		http.Error(w, text, http.StatusUnauthorized)
	}
	p, err := a.oidcProvider(r.Context())
	if err != nil {
		fail("Provider", err)
		return
	}
	c, err := r.Cookie(loginCookie)
	var ls loginState
	if err != nil || !a.verify(c.Value, &ls) || ls.Exp < time.Now().Unix() || ls.State != r.URL.Query().Get("state") {
		fail("ungültiger State, bitte erneut anmelden", err)
		return
	}
	a.setCookie(w, loginCookie, "", -1)
	if e := r.URL.Query().Get("error"); e != "" {
		fail(e+": "+r.URL.Query().Get("error_description"), nil)
		return
	}
	tok, err := a.oauth.Exchange(oidcCtx(r.Context()), r.URL.Query().Get("code"), oauth2.VerifierOption(ls.Verifier))
	if err != nil {
		fail("Token-Austausch", err)
		return
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		fail("kein id_token", nil)
		return
	}
	idt, err := p.Verifier(&oidc.Config{ClientID: a.cfg.OIDCClientID}).Verify(oidcCtx(r.Context()), rawID)
	if err != nil {
		fail("id_token ungültig", err)
		return
	}
	if idt.Nonce != ls.Nonce {
		fail("id_token ungültig (Nonce passt nicht), bitte erneut anmelden", nil)
		return
	}
	claims := map[string]any{}
	_ = idt.Claims(&claims)
	if claims["email"] == nil || claims[a.cfg.OIDCGroupsClaim] == nil {
		if ui, err := p.UserInfo(oidcCtx(r.Context()), oauth2.StaticTokenSource(tok)); err == nil {
			extra := map[string]any{}
			_ = ui.Claims(&extra)
			for k, v := range extra {
				if _, ok := claims[k]; !ok {
					claims[k] = v
				}
			}
		}
	}
	str := func(k string) string { s, _ := claims[k].(string); return s }
	u := User{Sub: idt.Subject, Name: str("name"), Username: str("preferred_username"), Email: str("email"),
		Exp: time.Now().Add(12 * time.Hour).Unix()}
	if u.Username == "" {
		u.Username = str("nickname")
	}
	if u.Name == "" {
		u.Name = u.Username
	}
	if u.Name == "" {
		u.Name = u.Email
	}
	switch g := claims[a.cfg.OIDCGroupsClaim].(type) {
	case []any:
		for _, x := range g {
			if s, ok := x.(string); ok {
				u.Groups = append(u.Groups, s)
			}
		}
	case string:
		u.Groups = splitList(g)
	}
	a.setCookie(w, sessionCookie, a.sign(u), 12*3600)
	slog.Info("Login", "name", u.Name, "username", u.Username, "email", u.Email, "groups", u.Groups, "admin", a.IsAdmin(&u))
	http.Redirect(w, r, "/", http.StatusFound)
}

func (a *Auth) HandleLogout(w http.ResponseWriter, r *http.Request) {
	a.setCookie(w, sessionCookie, "", -1)
	if a.cfg.AuthMode != "oidc" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/static/app.css">
<body class="bg-slate-100 grid place-items-center h-screen"><div class="card p-8 text-center space-y-4">
<p class="text-slate-700">Du wurdest abgemeldet.</p><a class="btn-primary" href="/auth/login">Erneut anmelden</a></div></body>`)
}

// oidcHint explains common provider misconfigurations behind a login error.
func oidcHint(err error) string {
	if err == nil {
		return ""
	}
	e := err.Error()
	switch {
	case strings.Contains(e, `"HS256"`), strings.Contains(e, `"HS384"`), strings.Contains(e, `"HS512"`):
		return "Der Provider signiert das id_token mit dem Client-Secret (HS256). " +
			"Bei Authentik im OAuth2-Provider unter „Signing Key“ ein Zertifikat wählen " +
			"(z.B. „authentik Self-signed Certificate“), dann wird mit RS256 signiert."
	case strings.Contains(e, "expected audience"):
		return "OIDC_CLIENT_ID gehört nicht zum Provider, der das Token ausgestellt hat."
	case strings.Contains(e, "issued by a different provider"):
		return "OIDC_ISSUER passt nicht zum Issuer im Token (bei Authentik: Issuer-Modus des Providers prüfen)."
	case strings.Contains(e, "token is expired"), strings.Contains(e, "before the nbf"):
		return "Die Uhren von Container und Provider weichen ab (NTP prüfen)."
	case strings.Contains(e, "invalid_client"), strings.Contains(e, "unauthorized_client"):
		return "OIDC_CLIENT_ID oder OIDC_CLIENT_SECRET stimmen nicht; Client-Typ muss „Confidential“ sein."
	}
	return ""
}
