package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------- vistas JSON ----------

type pubUser struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Avatar  string `json:"avatar,omitempty"`
	Elo     int    `json:"elo"`
	Wins    int    `json:"wins"`
	Losses  int    `json:"losses"`
	Discord string `json:"discord,omitempty"` // solo para el equipo
	Strikes int    `json:"strikes,omitempty"`
	Role    string `json:"role,omitempty"`
	Ban     string `json:"ban,omitempty"`
}

func pub(u *User, private bool) pubUser {
	p := pubUser{ID: u.ID, Name: u.Name, Avatar: u.Avatar, Elo: u.Elo, Wins: u.Wins, Losses: u.Losses}
	if private {
		p.Discord, p.Strikes, p.Role, p.Ban = u.DiscordName, u.Strikes, u.Role, u.BanReason
	}
	return p
}

type matchView struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	IHost       bool       `json:"i_host"`
	Arena       string     `json:"arena,omitempty"`
	Opp         pubUser    `json:"opp"`
	MyElo0      int        `json:"my_elo_before"`
	OppElo0     int        `json:"opp_elo_before"`
	MyReport    *bool      `json:"my_report"`
	OppReported bool       `json:"opp_reported"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	Won         *bool      `json:"won,omitempty"`
	Delta       int        `json:"delta"`
	How         string     `json:"how,omitempty"`
	SanctionMe  bool       `json:"sanction_me,omitempty"`
	MyAppeals   int        `json:"my_appeals"`
	Created     time.Time  `json:"created"`
}

func (r *Ranked) viewLocked(m *Match, uid int64) matchView {
	opp := r.d.Users[m.Other(uid)]
	v := matchView{ID: m.ID, Status: m.Status, IHost: m.Host == uid, Arena: m.Arena, Opp: pub(opp, false), Created: m.Created}
	if m.P1 == uid {
		v.MyElo0, v.OppElo0, v.MyReport, v.OppReported, v.Delta = m.Elo1, m.Elo2, m.R1, m.R2 != nil, m.D1
	} else {
		v.MyElo0, v.OppElo0, v.MyReport, v.OppReported, v.Delta = m.Elo2, m.Elo1, m.R2, m.R1 != nil, m.D2
	}
	switch m.Status {
	case StWaitArena:
		d := m.Created.Add(ArenaTimeout)
		v.Deadline = &d
	case StPlaying:
		if m.FirstRepAt != nil {
			d := m.FirstRepAt.Add(ReportTimeout)
			v.Deadline = &d
		}
	case StDisputed:
		if m.DisputeAt != nil {
			d := m.DisputeAt.Add(DisputeTimeout)
			v.Deadline = &d
		}
	case StDone:
		w := m.Winner == uid
		v.Won = &w
		v.SanctionMe = m.Sanctioned && m.Liar == uid
	}
	v.How = m.How
	for _, a := range r.d.Appeals {
		if a.MatchID == m.ID && a.UserID == uid {
			v.MyAppeals++
		}
	}
	return v
}

// ---------- jugador ----------

func (a *App) apiState(w http.ResponseWriter, r *http.Request, u *User) {
	rk := a.rk
	rk.mu.Lock()
	defer rk.mu.Unlock()
	now := rk.now()
	u.LastSeen = now
	out := map[string]any{"me": pub(u, true), "banned": u.Banned(), "ban_reason": u.BanReason, "max_strikes": MaxStrikes, "now": now}
	if q := rk.queue[u.ID]; q != nil {
		q.LastPoll = now
		wait := now.Sub(q.Joined)
		out["queue"] = map[string]any{"wait_s": int(wait.Seconds()), "tol": tolerance(wait), "players": len(rk.queue)}
	}
	// partida activa, o la última terminada que aún no ha visto
	var cur, unseen *Match
	var disputes []matchView
	for _, m := range rk.d.Matches {
		if !m.Has(u.ID) {
			continue
		}
		if m.Active() {
			cur = m
		}
		acked := (m.P1 == u.ID && m.Ack1) || (m.P2 == u.ID && m.Ack2)
		if !m.Active() && m.Status != StDisputed && !acked && m.Finished != nil && now.Sub(*m.Finished) < 7*24*time.Hour {
			if unseen == nil || m.Finished.After(*unseen.Finished) {
				unseen = m
			}
		}
		if m.Status == StDisputed || (m.DisputeAt != nil && m.Finished != nil && now.Sub(*m.Finished) < 7*24*time.Hour) {
			disputes = append(disputes, rk.viewLocked(m, u.ID))
		}
	}
	if cur != nil {
		out["match"] = rk.viewLocked(cur, u.ID)
	} else if unseen != nil {
		out["result"] = rk.viewLocked(unseen, u.ID)
	}
	sort.Slice(disputes, func(i, j int) bool { return disputes[i].Created.After(disputes[j].Created) })
	out["disputes"] = disputes
	if u.IsMod() {
		n := 0
		for _, m := range rk.d.Matches {
			if m.Status == StDisputed {
				n++
			}
		}
		out["mod_pending"] = n
	}
	jsonOut(w, out)
}

func (a *App) apiLeaderboard(w http.ResponseWriter, r *http.Request) {
	rk := a.rk
	rk.mu.Lock()
	var list []pubUser
	for _, u := range rk.d.Users {
		if u.Wins+u.Losses > 0 && u.BanReason == "" {
			list = append(list, pub(u, false))
		}
	}
	rk.mu.Unlock()
	sort.Slice(list, func(i, j int) bool {
		if list[i].Elo != list[j].Elo {
			return list[i].Elo > list[j].Elo
		}
		return list[i].ID < list[j].ID
	})
	if len(list) > 200 {
		list = list[:200]
	}
	jsonOut(w, map[string]any{"players": list})
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(v)
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonOut(w, map[string]bool{"ok": true})
}

func (a *App) apiName(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct{ Name string }
	if readJSON(r, &b) != nil {
		jsonErr(w, 400, "petición no válida")
		return
	}
	n := cleanName(b.Name)
	if utf8.RuneCountInString(n) < 2 {
		jsonErr(w, 400, "El nombre tiene que tener al menos 2 caracteres.")
		return
	}
	a.rk.mu.Lock()
	for _, o := range a.rk.d.Users {
		if o.ID != u.ID && strings.EqualFold(o.Name, n) {
			a.rk.mu.Unlock()
			jsonErr(w, 400, "Ese nombre ya lo usa otro jugador.")
			return
		}
	}
	u.Name = n
	a.rk.dirty = true
	a.rk.mu.Unlock()
	done(w, nil)
}

func (a *App) apiQueueJoin(w http.ResponseWriter, r *http.Request, u *User) {
	done(w, a.rk.JoinQueue(u.ID))
}
func (a *App) apiQueueLeave(w http.ResponseWriter, r *http.Request, u *User) {
	a.rk.LeaveQueue(u.ID)
	done(w, nil)
}
func (a *App) apiArena(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct{ Arena string }
	if readJSON(r, &b) != nil {
		jsonErr(w, 400, "petición no válida")
		return
	}
	done(w, a.rk.SetArena(u.ID, b.Arena))
}
func (a *App) apiCancel(w http.ResponseWriter, r *http.Request, u *User) {
	done(w, a.rk.Cancel(u.ID))
}
func (a *App) apiReport(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct{ Win *bool }
	if readJSON(r, &b) != nil || b.Win == nil {
		jsonErr(w, 400, "petición no válida")
		return
	}
	done(w, a.rk.Report(u.ID, *b.Win))
}
func (a *App) apiAck(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct{ ID string }
	readJSON(r, &b)
	a.rk.Ack(u.ID, b.ID)
	done(w, nil)
}

// ---------- apelaciones y capturas ----------

var uploadName = regexp.MustCompile(`^[0-9a-f]{32}\.(png|jpg|gif|webp)$`)

const maxUpload = 6 << 20

func (a *App) apiAppeal(w http.ResponseWriter, r *http.Request, u *User) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+(64<<10))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		jsonErr(w, 400, "La captura es demasiado grande (máximo 6 MB).")
		return
	}
	defer r.MultipartForm.RemoveAll()
	mid := strings.TrimSpace(r.FormValue("match_id"))
	link := strings.TrimSpace(r.FormValue("link"))
	note := strings.TrimSpace(r.FormValue("note"))
	if utf8.RuneCountInString(note) > 1000 {
		jsonErr(w, 400, "La explicación es demasiado larga (máximo 1000 caracteres).")
		return
	}
	if link != "" {
		if !strings.Contains(link, "://") {
			link = "https://" + link
		}
		pu, err := url.Parse(link)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" || len(link) > 400 {
			jsonErr(w, 400, "Ese enlace no parece válido.")
			return
		}
		link = pu.String()
	}
	img := ""
	if f, _, err := r.FormFile("image"); err == nil {
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxUpload+1))
		if err != nil || len(data) > maxUpload {
			jsonErr(w, 400, "La captura es demasiado grande (máximo 6 MB).")
			return
		}
		ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}[http.DetectContentType(data)]
		if ext == "" {
			jsonErr(w, 400, "La captura tiene que ser una imagen (PNG, JPG, GIF o WEBP).")
			return
		}
		img = randHex(16) + "." + ext
		if err := os.WriteFile(filepath.Join(a.cfg.DataDir, "uploads", img), data, 0o640); err != nil {
			log.Printf("ERROR guardando captura: %v", err)
			jsonErr(w, 500, "No pude guardar la captura.")
			return
		}
	}
	if img == "" && link == "" && note == "" {
		jsonErr(w, 400, "Pon al menos una captura, un clip o una explicación.")
		return
	}
	if err := a.rk.AddAppeal(u.ID, mid, img, link, note); err != nil {
		if img != "" {
			os.Remove(filepath.Join(a.cfg.DataDir, "uploads", img))
		}
		jsonErr(w, 400, err.Error())
		return
	}
	log.Printf("APELACIÓN: %q en la partida %s", u.Name, mid)
	done(w, nil)
}

func (a *App) apiUpload(w http.ResponseWriter, r *http.Request, u *User) {
	name := r.PathValue("name")
	if !uploadName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	a.rk.mu.Lock()
	allowed := u.IsMod()
	if !allowed {
		for _, ap := range a.rk.d.Appeals {
			if ap.Image == name && ap.UserID == u.ID {
				allowed = true
				break
			}
		}
	}
	a.rk.mu.Unlock()
	if !allowed {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Disposition", "inline")
	http.ServeFile(w, r, filepath.Join(a.cfg.DataDir, "uploads", name))
}

// ---------- equipo ----------

type appealView struct {
	UserID  int64     `json:"user_id"`
	Image   string    `json:"image,omitempty"`
	Link    string    `json:"link,omitempty"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
}

type modMatch struct {
	ID         string       `json:"id"`
	Status     string       `json:"status"`
	P1         pubUser      `json:"p1"`
	P2         pubUser      `json:"p2"`
	R1         *bool        `json:"r1"`
	R2         *bool        `json:"r2"`
	Arena      string       `json:"arena"`
	Created    time.Time    `json:"created"`
	DisputeAt  *time.Time   `json:"dispute_at"`
	Deadline   *time.Time   `json:"deadline,omitempty"`
	Appeals    []appealView `json:"appeals"`
	Winner     int64        `json:"winner,omitempty"`
	How        string       `json:"how,omitempty"`
	Liar       int64        `json:"liar,omitempty"`
	Sanctioned bool         `json:"sanctioned,omitempty"`
	ResolvedBy string       `json:"resolved_by,omitempty"`
}

func (a *App) apiModDisputes(w http.ResponseWriter, r *http.Request, u *User) {
	rk := a.rk
	rk.mu.Lock()
	var open, closed []modMatch
	for _, m := range rk.d.Matches {
		if m.DisputeAt == nil {
			continue
		}
		mm := modMatch{ID: m.ID, Status: m.Status, P1: pub(rk.d.Users[m.P1], true), P2: pub(rk.d.Users[m.P2], true),
			R1: m.R1, R2: m.R2, Arena: m.Arena, Created: m.Created, DisputeAt: m.DisputeAt,
			Winner: m.Winner, How: m.How, Liar: m.Liar, Sanctioned: m.Sanctioned}
		if m.Status == StDisputed {
			d := m.DisputeAt.Add(DisputeTimeout)
			mm.Deadline = &d
		}
		if m.ResolvedBy != 0 && rk.d.Users[m.ResolvedBy] != nil {
			mm.ResolvedBy = rk.d.Users[m.ResolvedBy].Name
		}
		for _, ap := range rk.d.Appeals {
			if ap.MatchID == m.ID {
				av := appealView{UserID: ap.UserID, Link: ap.Link, Note: ap.Note, Created: ap.Created}
				if ap.Image != "" {
					av.Image = "/api/uploads/" + ap.Image
				}
				mm.Appeals = append(mm.Appeals, av)
			}
		}
		if m.Status == StDisputed {
			open = append(open, mm)
		} else {
			closed = append(closed, mm)
		}
	}
	rk.mu.Unlock()
	sort.Slice(open, func(i, j int) bool { return open[i].DisputeAt.Before(*open[j].DisputeAt) })
	sort.Slice(closed, func(i, j int) bool { return closed[i].DisputeAt.After(*closed[j].DisputeAt) })
	if len(closed) > 30 {
		closed = closed[:30]
	}
	jsonOut(w, map[string]any{"open": open, "closed": closed})
}

func (a *App) apiModResolve(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct {
		ID       string
		Winner   string
		Sanction bool
	}
	if readJSON(r, &b) != nil {
		jsonErr(w, 400, "petición no válida")
		return
	}
	err := a.rk.Resolve(u.ID, b.ID, b.Winner, b.Sanction)
	if err == nil {
		log.Printf("EQUIPO: %q resolvió la disputa %s → %s (sanción=%v)", u.Name, b.ID, b.Winner, b.Sanction)
	}
	done(w, err)
}

func (a *App) apiAdminUsers(w http.ResponseWriter, r *http.Request, u *User) {
	rk := a.rk
	rk.mu.Lock()
	var list []pubUser
	for _, x := range rk.d.Users {
		list = append(list, pub(x, true))
	}
	n := len(rk.d.Log)
	logs := make([]*LogEntry, 0, 50)
	for i := n - 1; i >= 0 && len(logs) < 50; i-- {
		logs = append(logs, rk.d.Log[i])
	}
	rk.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Elo > list[j].Elo })
	jsonOut(w, map[string]any{"users": list, "log": logs})
}

func (r *Ranked) logLocked(by *User, target *User, what string) {
	r.d.Log = append(r.d.Log, &LogEntry{When: r.now(), By: by.Name + " (@" + by.DiscordName + ")",
		Target: target.Name + " (@" + target.DiscordName + ")", What: what})
	if len(r.d.Log) > 2000 {
		r.d.Log = r.d.Log[len(r.d.Log)-2000:]
	}
	log.Printf("ADMIN: %s → %s: %s", by.Name, target.Name, what)
}

// Acciones de admin sobre un jugador. Solo se aplica lo que venga en la petición.
func (a *App) apiAdminUser(w http.ResponseWriter, r *http.Request, u *User) {
	var b struct {
		ID           int64
		Role         string
		ResetStrikes bool
		Strikes      *int
		Elo          *int
		Ban          *string // texto = banear con ese motivo; "" = desbanear
	}
	if readJSON(r, &b) != nil {
		jsonErr(w, 400, "petición no válida")
		return
	}
	rk := a.rk
	rk.mu.Lock()
	defer rk.mu.Unlock()
	t := rk.d.Users[b.ID]
	if t == nil {
		jsonErr(w, 400, "Jugador no encontrado.")
		return
	}
	if t.Role == "admin" && t.ID != u.ID && (b.Ban != nil || b.Role != "") {
		jsonErr(w, 400, "A otro admin no se le puede banear ni cambiar el rol desde aquí (se cambia en el VPS).")
		return
	}
	if b.Role != "" {
		if b.Role != "player" && b.Role != "mod" {
			jsonErr(w, 400, "Rol no válido.")
			return
		}
		if t.Role == "admin" {
			jsonErr(w, 400, "Los admins se cambian en el archivo de configuración del VPS.")
			return
		}
		if t.Role != b.Role {
			t.Role = b.Role
			rk.logLocked(u, t, "rol → "+b.Role)
		}
	}
	if b.ResetStrikes {
		z := 0
		b.Strikes = &z
	}
	if b.Strikes != nil {
		v := *b.Strikes
		if v < 0 || v > 10 {
			jsonErr(w, 400, "Los strikes van de 0 a 10.")
			return
		}
		if v != t.Strikes {
			rk.logLocked(u, t, "strikes "+itoa(t.Strikes)+" → "+itoa(v))
			t.Strikes = v
		}
	}
	if b.Elo != nil {
		v := *b.Elo
		if v < 0 || v > 5000 {
			jsonErr(w, 400, "Los puntos van de 0 a 5000.")
			return
		}
		if v != t.Elo {
			rk.logLocked(u, t, "puntos "+itoa(t.Elo)+" → "+itoa(v))
			t.Elo = v
		}
	}
	if b.Ban != nil {
		reason := []rune(strings.TrimSpace(strings.Map(func(c rune) rune {
			if c < 32 || c == 127 {
				return -1
			}
			return c
		}, *b.Ban)))
		if len(reason) > 120 {
			reason = reason[:120]
		}
		if r := string(reason); r != t.BanReason {
			if r == "" {
				rk.logLocked(u, t, "desbaneado")
			} else {
				rk.logLocked(u, t, "baneado: "+r)
				delete(rk.queue, t.ID)
			}
			t.BanReason = r
		}
	}
	rk.dirty = true
	jsonOut(w, map[string]bool{"ok": true})
}

func itoa(i int) string { return strconv.Itoa(i) }
