package main

import (
	"context"
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

func main() {
	cfg := loadAppConfig()
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	// must run before anything opens a TLS connection
	setupCACerts(env("EXTRA_CA_CERTS", "/certs"), cfg.DataDir)
	auth, err := NewAuth(cfg)
	if err != nil {
		log.Fatal(err)
	}
	settings := NewSettingsStore(cfg.DataDir)
	webRoot, _ := fs.Sub(webFS, "web")
	tmpl, err := loadTemplates(webRoot)
	if err != nil {
		log.Fatal(err)
	}
	srv := &Server{
		cfg:      cfg,
		auth:     auth,
		settings: settings,
		repo:     NewRepo(filepath.Join(cfg.DataDir, "repo"), settings),
		drafts:   NewDraftStore(filepath.Join(cfg.DataDir, "drafts")),
		tmpl:     tmpl,
	}

	// keep the working copy in sync with the remote
	go func() {
		for {
			if settings.Get().Configured() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if err := srv.repo.Sync(ctx); err != nil {
					log.Printf("sync: %v", err)
				}
				cancel()
			}
			time.Sleep(cfg.SyncInterval)
		}
	}()

	mux := http.NewServeMux()
	srv.routes(mux)
	static, _ := fs.Sub(webFS, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /auth/login", auth.HandleLogin)
	mux.HandleFunc("GET /auth/callback", auth.HandleCallback)
	mux.HandleFunc("GET /auth/logout", auth.HandleLogout)

	h := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           logRequests(auth.Middleware(mux)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("Prometheus Config UI läuft auf %s (auth=%s)", cfg.ListenAddr, cfg.AuthMode)
		if err := h.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = h.Shutdown(ctx)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			log.Printf("%s %s", r.Method, r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}
