// Prinova Ranked — ladder 1v1 para la comunidad de Prinova (AO: Netplay).
// Un solo programa: web + API + datos en un archivo JSON. Sin dependencias externas.
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

type Config struct {
	Addr          string
	DataDir       string
	PublicURL     string
	ClientID      string
	ClientSecret  string
	Admins        map[string]bool // IDs o usuarios de Discord (en minúsculas)
	DevLogin      bool
	SecureCookies bool
}

func main() {
	var cfg Config
	var admins string
	flag.StringVar(&cfg.Addr, "addr", ":8080", "dirección donde escucha la web")
	flag.StringVar(&cfg.DataDir, "data", "prinova-data", "carpeta de datos")
	flag.StringVar(&cfg.PublicURL, "public-url", "", "dirección pública de la web, p. ej. http://66.55.64.157:8080")
	flag.StringVar(&admins, "admins", "", "usuarios o IDs de Discord con rol admin, separados por comas")
	flag.BoolVar(&cfg.DevLogin, "dev-login", false, "SOLO PRUEBAS: permite entrar sin Discord")
	flag.Parse()

	cfg.ClientID = strings.TrimSpace(os.Getenv("DISCORD_CLIENT_ID"))
	cfg.ClientSecret = strings.TrimSpace(os.Getenv("DISCORD_CLIENT_SECRET"))
	if admins == "" {
		admins = os.Getenv("PRINOVA_ADMINS")
	}
	cfg.Admins = map[string]bool{}
	for _, a := range strings.Split(admins, ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			cfg.Admins[a] = true
		}
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.PublicURL == "" {
		cfg.PublicURL = "http://localhost" + cfg.Addr
	}
	cfg.SecureCookies = strings.HasPrefix(cfg.PublicURL, "https://")
	if !cfg.DevLogin && (cfg.ClientID == "" || cfg.ClientSecret == "") {
		log.Fatal("Faltan DISCORD_CLIENT_ID y DISCORD_CLIENT_SECRET (van en /etc/prinova/prinova.env).")
	}
	if cfg.DevLogin {
		log.Print("AVISO: -dev-login activado. Cualquiera puede entrar sin Discord. No lo uses en el VPS.")
	}

	st, err := OpenStore(cfg.DataDir)
	if err != nil {
		log.Fatalf("No pude abrir los datos en %s: %v", cfg.DataDir, err)
	}
	rk := NewRanked(st)
	app := &App{cfg: cfg, rk: rk}

	stop := make(chan struct{})
	go func() {
		mm, tk, fl := time.NewTicker(time.Second), time.NewTicker(5*time.Second), time.NewTicker(2*time.Second)
		for {
			select {
			case <-mm.C:
				rk.Matchmake()
			case <-tk.C:
				rk.Tick()
			case <-fl.C:
				if err := rk.Flush(); err != nil {
					log.Printf("ERROR guardando datos: %v", err)
				}
			case <-stop:
				return
			}
		}
	}()

	srv := &http.Server{Addr: cfg.Addr, Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 60 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		log.Printf("Prinova Ranked escuchando en %s — %s", cfg.Addr, cfg.PublicURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("No pude abrir %s: %v", cfg.Addr, err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	if err := rk.Flush(); err != nil {
		log.Printf("ERROR guardando al salir: %v", err)
	}
	log.Print("Prinova Ranked detenido. Datos guardados.")
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		b, _ := fs.ReadFile(sub, "index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
	})
	mux.Handle("GET /prinova-mark.png", static)
	mux.Handle("GET /prinova-logo.png", static)

	mux.HandleFunc("GET /auth/login", a.authLogin)
	mux.HandleFunc("GET /auth/callback", a.authCallback)
	mux.HandleFunc("POST /auth/logout", a.authLogout)
	if a.cfg.DevLogin {
		mux.HandleFunc("GET /auth/dev", a.authDev)
	}

	mux.HandleFunc("GET /api/state", a.user(a.apiState))
	mux.HandleFunc("GET /api/leaderboard", a.apiLeaderboard)
	mux.HandleFunc("POST /api/name", a.user(a.apiName))
	mux.HandleFunc("POST /api/queue/join", a.user(a.apiQueueJoin))
	mux.HandleFunc("POST /api/queue/leave", a.user(a.apiQueueLeave))
	mux.HandleFunc("POST /api/match/arena", a.user(a.apiArena))
	mux.HandleFunc("POST /api/match/cancel", a.user(a.apiCancel))
	mux.HandleFunc("POST /api/match/report", a.user(a.apiReport))
	mux.HandleFunc("POST /api/match/ack", a.user(a.apiAck))
	mux.HandleFunc("POST /api/appeal", a.user(a.apiAppeal))
	mux.HandleFunc("GET /api/uploads/{name}", a.user(a.apiUpload))
	mux.HandleFunc("GET /api/mod/disputes", a.mod(a.apiModDisputes))
	mux.HandleFunc("POST /api/mod/resolve", a.mod(a.apiModResolve))
	mux.HandleFunc("GET /api/admin/users", a.admin(a.apiAdminUsers))
	mux.HandleFunc("POST /api/admin/user", a.admin(a.apiAdminUser))
	return secHeaders(mux)
}

func secHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' https://cdn.discordapp.com data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.ServeHTTP(w, r)
	})
}
