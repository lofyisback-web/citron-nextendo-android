package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

type App struct {
	cfg Config
	rk  *Ranked
}

const (
	sessCookie  = "prinova_s"
	stateCookie = "prinova_state"
	sessionTTL  = 30 * 24 * time.Hour
)

var discordHTTP = &http.Client{Timeout: 15 * time.Second}

func hashTok(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

func (a *App) redirectURI() string { return a.cfg.PublicURL + "/auth/callback" }

func (a *App) setCookie(w http.ResponseWriter, name, val string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode})
}

func (a *App) authLogin(w http.ResponseWriter, r *http.Request) {
	st := randHex(16)
	a.setCookie(w, stateCookie, st, 600)
	q := url.Values{}
	q.Set("client_id", a.cfg.ClientID)
	q.Set("redirect_uri", a.redirectURI())
	q.Set("response_type", "code")
	q.Set("scope", "identify")
	q.Set("state", st)
	http.Redirect(w, r, "https://discord.com/oauth2/authorize?"+q.Encode(), http.StatusFound)
}

type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
	Avatar     string `json:"avatar"`
}

func (a *App) authCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(stateCookie)
	st := r.URL.Query().Get("state")
	if err != nil || st == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(st)) != 1 {
		http.Error(w, "El inicio de sesión caducó o no es válido. Vuelve a intentarlo desde la página principal.", http.StatusBadRequest)
		return
	}
	a.setCookie(w, stateCookie, "", -1)
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Redirect(w, r, "/", http.StatusFound) // canceló en Discord
		return
	}
	form := url.Values{}
	form.Set("client_id", a.cfg.ClientID)
	form.Set("client_secret", a.cfg.ClientSecret)
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", a.redirectURI())
	resp, err := discordHTTP.PostForm("https://discord.com/api/oauth2/token", form)
	if err != nil {
		log.Printf("LOGIN: error hablando con Discord: %v", err)
		http.Error(w, "No pude hablar con Discord. Inténtalo de nuevo.", http.StatusBadGateway)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(body, &tok) != nil || tok.AccessToken == "" {
		log.Printf("LOGIN: Discord rechazó el código (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		http.Error(w, "Discord rechazó el inicio de sesión. Revisa el Client ID/Secret y la Redirect URL en el portal de Discord.", http.StatusBadGateway)
		return
	}
	req, _ := http.NewRequest("GET", "https://discord.com/api/users/@me", nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err = discordHTTP.Do(req)
	if err != nil {
		http.Error(w, "No pude leer tu usuario de Discord.", http.StatusBadGateway)
		return
	}
	var du discordUser
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&du)
	resp.Body.Close()
	if err != nil || du.ID == "" {
		http.Error(w, "No pude leer tu usuario de Discord.", http.StatusBadGateway)
		return
	}
	a.loginAs(w, r, du)
}

func cleanName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s))
	for utf8.RuneCountInString(s) > 20 {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

func (a *App) loginAs(w http.ResponseWriter, r *http.Request, du discordUser) {
	rk := a.rk
	rk.mu.Lock()
	u := rk.byDis[du.ID]
	now := rk.now()
	if u == nil {
		name := cleanName(du.GlobalName)
		if name == "" {
			name = cleanName(du.Username)
		}
		u = &User{ID: rk.d.NextUserID, DiscordID: du.ID, Name: name, Elo: StartElo, Role: "player", Created: now}
		rk.d.NextUserID++
		rk.d.Users[u.ID] = u
		rk.byDis[du.ID] = u
		log.Printf("LOGIN: jugador nuevo #%d %q (Discord %s / %s)", u.ID, u.Name, du.Username, du.ID)
	}
	u.DiscordName = du.Username
	u.Avatar = ""
	if du.Avatar != "" && isHexish(du.Avatar) && isDigits(du.ID) {
		u.Avatar = "https://cdn.discordapp.com/avatars/" + du.ID + "/" + du.Avatar + ".png?size=64"
	}
	if a.cfg.Admins[strings.ToLower(du.ID)] || a.cfg.Admins[strings.ToLower(du.Username)] {
		u.Role = "admin"
	} else if u.Role == "admin" {
		u.Role = "mod" // ya no está en la lista de admins
	}
	u.LastSeen = now
	tok := randHex(32)
	rk.d.Sessions[hashTok(tok)] = &Session{UserID: u.ID, Expires: now.Add(sessionTTL)}
	rk.dirty = true
	rk.mu.Unlock()
	a.setCookie(w, sessCookie, tok, int(sessionTTL/time.Second))
	http.Redirect(w, r, "/", http.StatusFound)
}

func isHexish(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c == '_') {
			return false
		}
	}
	return len(s) > 0 && len(s) < 64
}
func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0 && len(s) < 25
}

// Solo pruebas locales (-dev-login): /auth/dev?name=Ana
func (a *App) authDev(w http.ResponseWriter, r *http.Request) {
	n := cleanName(r.URL.Query().Get("name"))
	if n == "" {
		n = "Tester"
	}
	a.loginAs(w, r, discordUser{ID: "dev-" + strings.ToLower(n), Username: strings.ToLower(n), GlobalName: n})
}

func (a *App) authLogout(w http.ResponseWriter, r *http.Request) {
	if !csrfOK(r) {
		http.Error(w, "petición no válida", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessCookie); err == nil {
		a.rk.mu.Lock()
		delete(a.rk.d.Sessions, hashTok(c.Value))
		a.rk.dirty = true
		a.rk.mu.Unlock()
	}
	a.setCookie(w, sessCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// Las peticiones que cambian algo deben llevar esta cabecera (otra web no puede ponerla).
func csrfOK(r *http.Request) bool { return r.Header.Get("X-Prinova") == "1" }

func (a *App) currentUser(r *http.Request) *User {
	c, err := r.Cookie(sessCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	a.rk.mu.Lock()
	defer a.rk.mu.Unlock()
	s := a.rk.d.Sessions[hashTok(c.Value)]
	if s == nil || a.rk.now().After(s.Expires) {
		return nil
	}
	return a.rk.d.Users[s.UserID]
}

type handler func(w http.ResponseWriter, r *http.Request, u *User)

func (a *App) user(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && !csrfOK(r) {
			jsonErr(w, http.StatusForbidden, "petición no válida")
			return
		}
		u := a.currentUser(r)
		if u == nil {
			jsonErr(w, http.StatusUnauthorized, "Inicia sesión con Discord.")
			return
		}
		h(w, r, u)
	}
}

func (a *App) mod(h handler) http.HandlerFunc {
	return a.user(func(w http.ResponseWriter, r *http.Request, u *User) {
		if !u.IsMod() {
			jsonErr(w, http.StatusForbidden, "Solo para el equipo de Prinova.")
			return
		}
		h(w, r, u)
	})
}

func (a *App) admin(h handler) http.HandlerFunc {
	return a.user(func(w http.ResponseWriter, r *http.Request, u *User) {
		if !u.IsAdmin() {
			jsonErr(w, http.StatusForbidden, "Solo para administradores.")
			return
		}
		h(w, r, u)
	})
}

func jsonOut(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
