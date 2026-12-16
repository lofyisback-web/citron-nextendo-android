package main

import (
	"errors"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// ---------- reglas (fáciles de cambiar) ----------
const (
	StartElo       = 1000
	KFactor        = 32
	MaxStrikes     = 3
	LiarPenalty    = 25
	ReportTimeout  = 15 * time.Minute // si el rival no reporta, vale lo del primero
	DisputeTimeout = 24 * time.Hour   // si nadie apela, se anula
	ArenaTimeout   = 10 * time.Minute // si el host no pone la arena, se cancela
	PlayTimeout    = 2 * time.Hour    // si nadie reporta nada, se anula
	QueueStale     = 20 * time.Second // si la página deja de preguntar, sale de la cola
)

var errNo = func(msg string) error { return errors.New(msg) }

// Tolerancia de Elo según el tiempo en cola.
func tolerance(wait time.Duration) int {
	switch {
	case wait < 15*time.Second:
		return 100
	case wait < 30*time.Second:
		return 200
	case wait < 60*time.Second:
		return 350
	case wait < 120*time.Second:
		return 600
	default:
		return 100000 // con poca gente, tras 2 min vale cualquiera
	}
}

func expected(a, b int) float64 { return 1 / (1 + math.Pow(10, float64(b-a)/400)) }

func newElo(a, b int, win bool) int {
	s := 0.0
	if win {
		s = 1
	}
	r := int(math.Round(float64(a) + KFactor*(s-expected(a, b))))
	if r < 0 {
		r = 0
	}
	return r
}

// ---------- cola (en memoria, protegida por s.mu) ----------

type qEntry struct {
	Joined   time.Time
	LastPoll time.Time
}

type Ranked struct {
	*Store
	queue map[int64]*qEntry
	now   func() time.Time
}

func NewRanked(s *Store) *Ranked {
	return &Ranked{Store: s, queue: map[int64]*qEntry{}, now: time.Now}
}

func (r *Ranked) activeMatchLocked(uid int64) *Match {
	for _, m := range r.d.Matches {
		if m.Has(uid) && m.Active() {
			return m
		}
	}
	return nil
}

func (r *Ranked) JoinQueue(uid int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := r.d.Users[uid]
	if u == nil {
		return errNo("usuario desconocido")
	}
	if u.Banned() {
		if u.BanReason != "" {
			return errNo("Estás baneado de ranked: " + u.BanReason)
		}
		return errNo("Estás suspendido de ranked (3 strikes). Habla con el equipo de Prinova.")
	}
	if r.activeMatchLocked(uid) != nil {
		return errNo("Ya estás en una partida.")
	}
	if _, ok := r.queue[uid]; !ok {
		now := r.now()
		r.queue[uid] = &qEntry{Joined: now, LastPoll: now}
	}
	return nil
}

func (r *Ranked) LeaveQueue(uid int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.queue, uid)
}

// Matchmake empareja a la gente en cola. Se llama cada segundo.
func (r *Ranked) Matchmake() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	type qi struct {
		uid int64
		e   *qEntry
	}
	var list []qi
	for uid, e := range r.queue {
		if now.Sub(e.LastPoll) > QueueStale || r.d.Users[uid] == nil {
			delete(r.queue, uid)
			continue
		}
		list = append(list, qi{uid, e})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].e.Joined.Before(list[j].e.Joined) })
	used := map[int64]bool{}
	for i, a := range list {
		if used[a.uid] {
			continue
		}
		ua := r.d.Users[a.uid]
		best, bestDiff := -1, 1<<30
		for j := i + 1; j < len(list); j++ {
			b := list[j]
			if used[b.uid] {
				continue
			}
			ub := r.d.Users[b.uid]
			diff := ua.Elo - ub.Elo
			if diff < 0 {
				diff = -diff
			}
			tol := tolerance(now.Sub(a.e.Joined))
			if t2 := tolerance(now.Sub(b.e.Joined)); t2 > tol {
				tol = t2
			}
			if diff <= tol && diff < bestDiff {
				best, bestDiff = j, diff
			}
		}
		if best < 0 {
			continue
		}
		b := list[best]
		used[a.uid], used[b.uid] = true, true
		delete(r.queue, a.uid)
		delete(r.queue, b.uid)
		r.createMatchLocked(a.uid, b.uid)
	}
}

func (r *Ranked) createMatchLocked(a, b int64) *Match {
	id := randCode(5)
	for r.d.Matches[id] != nil {
		id = randCode(5)
	}
	host := a
	if rand.Intn(2) == 1 {
		host = b
	}
	m := &Match{ID: id, P1: a, P2: b, Host: host, Status: StWaitArena, Created: r.now(),
		Elo1: r.d.Users[a].Elo, Elo2: r.d.Users[b].Elo}
	r.d.Matches[id] = m
	r.dirty = true
	return m
}

// Smash da IDs de arena de 5 caracteres; aceptamos letras y números.
func cleanArena(s string) (string, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "")
	if len(s) < 4 || len(s) > 8 {
		return "", false
	}
	for _, c := range s {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return "", false
		}
	}
	return s, true
}

func (r *Ranked) SetArena(uid int64, arena string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.activeMatchLocked(uid)
	if m == nil {
		return errNo("No estás en una partida.")
	}
	if m.Host != uid {
		return errNo("Solo el host pone el ID de la arena.")
	}
	a, ok := cleanArena(arena)
	if !ok {
		return errNo("Ese ID de arena no parece válido (son letras y números, como 5 caracteres).")
	}
	m.Arena = a
	if m.Status == StWaitArena {
		now := r.now()
		m.ArenaAt = &now
		m.Status = StPlaying
	}
	r.dirty = true
	return nil
}

func (r *Ranked) Cancel(uid int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.activeMatchLocked(uid)
	if m == nil {
		return errNo("No estás en una partida.")
	}
	if m.Status != StWaitArena {
		return errNo("La arena ya está creada: ahora toca jugar y reportar el resultado.")
	}
	r.closeLocked(m, StCancelled, "cancelada")
	return nil
}

func (r *Ranked) Report(uid int64, win bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.activeMatchLocked(uid)
	if m == nil {
		return errNo("No estás en una partida.")
	}
	if m.Status != StPlaying {
		return errNo("Todavía no hay arena: espera a que el host ponga el ID.")
	}
	v := win
	if m.P1 == uid {
		if m.R2 != nil && m.R1 != nil {
			return errNo("Ya reportaste.")
		}
		m.R1 = &v
	} else {
		if m.R1 != nil && m.R2 != nil {
			return errNo("Ya reportaste.")
		}
		m.R2 = &v
	}
	now := r.now()
	if m.FirstRepAt == nil {
		m.FirstRepAt = &now
	}
	r.dirty = true
	if m.R1 != nil && m.R2 != nil {
		if *m.R1 != *m.R2 { // uno dice "gané" y el otro "perdí": coinciden
			w := m.P1
			if !*m.R1 {
				w = m.P2
			}
			r.applyLocked(m, w, "acuerdo")
		} else {
			m.Status = StDisputed
			m.DisputeAt = &now
		}
	}
	return nil
}

func (r *Ranked) closeLocked(m *Match, status, how string) {
	now := r.now()
	m.Status, m.How, m.Finished = status, how, &now
	r.dirty = true
}

func (r *Ranked) applyLocked(m *Match, winner int64, how string) {
	u1, u2 := r.d.Users[m.P1], r.d.Users[m.P2]
	w1 := winner == m.P1
	b1, b2 := u1.Elo, u2.Elo
	u1.Elo = newElo(b1, b2, w1)
	u2.Elo = newElo(b2, b1, !w1)
	if w1 {
		u1.Wins++
		u2.Losses++
	} else {
		u2.Wins++
		u1.Losses++
	}
	m.D1, m.D2 = u1.Elo-b1, u2.Elo-b2
	m.Winner = winner
	r.closeLocked(m, StDone, how)
}

func (r *Ranked) hasAppealLocked(mid string) bool {
	for _, a := range r.d.Appeals {
		if a.MatchID == mid {
			return true
		}
	}
	return false
}

// Tick aplica los plazos. Se llama cada pocos segundos.
func (r *Ranked) Tick() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, m := range r.d.Matches {
		switch m.Status {
		case StWaitArena:
			if now.Sub(m.Created) > ArenaTimeout {
				r.closeLocked(m, StCancelled, "sin_arena")
			}
		case StPlaying:
			if m.FirstRepAt != nil && (m.R1 == nil) != (m.R2 == nil) && now.Sub(*m.FirstRepAt) > ReportTimeout {
				var w int64
				if m.R1 != nil {
					w = m.P2
					if *m.R1 {
						w = m.P1
					}
				} else {
					w = m.P1
					if *m.R2 {
						w = m.P2
					}
				}
				r.applyLocked(m, w, "tiempo")
			} else if m.FirstRepAt == nil && m.ArenaAt != nil && now.Sub(*m.ArenaAt) > PlayTimeout {
				r.closeLocked(m, StVoid, "sin_reporte")
			}
		case StDisputed:
			if m.DisputeAt != nil && now.Sub(*m.DisputeAt) > DisputeTimeout && !r.hasAppealLocked(m.ID) {
				r.closeLocked(m, StVoid, "sin_apelacion")
			}
		}
	}
	// limpia sesiones caducadas
	for k, s := range r.d.Sessions {
		if now.After(s.Expires) {
			delete(r.d.Sessions, k)
			r.dirty = true
		}
	}
}

func (r *Ranked) AddAppeal(uid int64, mid, image, link, note string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.d.Matches[mid]
	if m == nil || !m.Has(uid) {
		return errNo("Partida no encontrada.")
	}
	if m.Status != StDisputed {
		return errNo("Esa partida no está en disputa.")
	}
	n := 0
	for _, a := range r.d.Appeals {
		if a.MatchID == mid && a.UserID == uid {
			n++
		}
	}
	if n >= 3 {
		return errNo("Ya enviaste 3 apelaciones para esta partida.")
	}
	r.d.Appeals = append(r.d.Appeals, &Appeal{ID: r.d.NextAppealID, MatchID: mid, UserID: uid,
		Image: image, Link: link, Note: note, Created: r.now()})
	r.d.NextAppealID++
	r.dirty = true
	return nil
}

// Resolve: lo decide alguien del equipo. winner = "p1" | "p2" | "void".
func (r *Ranked) Resolve(modID int64, mid, winner string, sanction bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	mod := r.d.Users[modID]
	if mod == nil || !mod.IsMod() {
		return errNo("No tienes permiso.")
	}
	m := r.d.Matches[mid]
	if m == nil || m.Status != StDisputed {
		return errNo("Esa partida no está en disputa (puede que otro moderador ya la resolviera).")
	}
	m.ResolvedBy = modID
	if winner == "void" {
		r.closeLocked(m, StVoid, "equipo")
		return nil
	}
	var w int64
	switch winner {
	case "p1":
		w = m.P1
	case "p2":
		w = m.P2
	default:
		return errNo("Ganador no válido.")
	}
	r.applyLocked(m, w, "equipo")
	// en una disputa los dos dijeron lo mismo: exactamente uno mintió
	liar := m.P1
	if m.R1 != nil && *m.R1 == (w == m.P1) {
		liar = m.P2
	}
	m.Liar = liar
	if sanction {
		u := r.d.Users[liar]
		u.Strikes++
		u.Elo -= LiarPenalty
		if u.Elo < 0 {
			u.Elo = 0
		}
		if liar == m.P1 {
			m.D1 -= LiarPenalty
		} else {
			m.D2 -= LiarPenalty
		}
		m.Sanctioned = true
	}
	return nil
}

func (r *Ranked) Ack(uid int64, mid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.d.Matches[mid]
	if m == nil || m.Active() {
		return
	}
	if m.P1 == uid {
		m.Ack1 = true
	} else if m.P2 == uid {
		m.Ack2 = true
	}
	r.dirty = true
}
