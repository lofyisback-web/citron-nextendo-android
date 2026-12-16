package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ---------- modelo ----------

type User struct {
	ID          int64     `json:"id"`
	DiscordID   string    `json:"discord_id"`
	DiscordName string    `json:"discord_name"` // usuario de Discord (para el equipo)
	Name        string    `json:"name"`         // nombre que se muestra
	Avatar      string    `json:"avatar"`
	Elo         int       `json:"elo"`
	Wins        int       `json:"wins"`
	Losses      int       `json:"losses"`
	Strikes     int       `json:"strikes"`
	Role        string    `json:"role"`                 // player | mod | admin
	BanReason   string    `json:"ban_reason,omitempty"` // baneo manual (si no está vacío)
	Created     time.Time `json:"created"`
	LastSeen    time.Time `json:"last_seen"`
}

func (u *User) IsMod() bool   { return u.Role == "mod" || u.Role == "admin" }
func (u *User) IsAdmin() bool { return u.Role == "admin" }
func (u *User) Banned() bool  { return u.Strikes >= MaxStrikes || u.BanReason != "" }

// Estados de partida
const (
	StWaitArena = "esperando_arena" // el host tiene que poner el ID de la arena
	StPlaying   = "jugando"
	StDone      = "terminada"
	StDisputed  = "disputa"
	StVoid      = "anulada"
	StCancelled = "cancelada"
)

type Match struct {
	ID         string     `json:"id"`
	P1         int64      `json:"p1"`
	P2         int64      `json:"p2"`
	Host       int64      `json:"host"`
	Arena      string     `json:"arena"`
	Status     string     `json:"status"`
	Created    time.Time  `json:"created"`
	ArenaAt    *time.Time `json:"arena_at,omitempty"`
	R1         *bool      `json:"r1,omitempty"` // lo que reportó P1 (true = "gané")
	R2         *bool      `json:"r2,omitempty"`
	FirstRepAt *time.Time `json:"first_rep_at,omitempty"`
	DisputeAt  *time.Time `json:"dispute_at,omitempty"`
	Finished   *time.Time `json:"finished,omitempty"`
	Winner     int64      `json:"winner,omitempty"`
	Elo1       int        `json:"elo1"` // Elo antes de la partida
	Elo2       int        `json:"elo2"`
	D1         int        `json:"d1"` // cambio de Elo aplicado
	D2         int        `json:"d2"`
	How        string     `json:"how,omitempty"` // acuerdo | tiempo | equipo | sin_apelacion | sin_arena | cancelada
	ResolvedBy int64      `json:"resolved_by,omitempty"`
	Liar       int64      `json:"liar,omitempty"`
	Sanctioned bool       `json:"sanctioned,omitempty"`
	Ack1       bool       `json:"ack1"`
	Ack2       bool       `json:"ack2"`
}

func (m *Match) Has(uid int64) bool { return m.P1 == uid || m.P2 == uid }
func (m *Match) Other(uid int64) int64 {
	if m.P1 == uid {
		return m.P2
	}
	return m.P1
}
func (m *Match) Active() bool {
	return m.Status == StWaitArena || m.Status == StPlaying
}

type Appeal struct {
	ID      int64     `json:"id"`
	MatchID string    `json:"match_id"`
	UserID  int64     `json:"user_id"`
	Image   string    `json:"image,omitempty"` // nombre de archivo en uploads/
	Link    string    `json:"link,omitempty"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
}

type LogEntry struct {
	When   time.Time `json:"when"`
	By     string    `json:"by"`
	Target string    `json:"target"`
	What   string    `json:"what"`
}

type Session struct {
	UserID  int64     `json:"user_id"`
	Expires time.Time `json:"expires"`
}

type Data struct {
	NextUserID   int64               `json:"next_user_id"`
	NextAppealID int64               `json:"next_appeal_id"`
	Users        map[int64]*User     `json:"users"`
	Matches      map[string]*Match   `json:"matches"`
	Appeals      []*Appeal           `json:"appeals"`
	Sessions     map[string]*Session `json:"sessions"` // clave = sha256 del token
	Log          []*LogEntry         `json:"log"`      // acciones del equipo
}

// ---------- almacén: un archivo JSON, escritura atómica ----------

type Store struct {
	mu    sync.Mutex
	d     *Data
	path  string
	dirty bool
	byDis map[string]*User
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "uploads"), 0o750); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "prinova.json"), byDis: map[string]*User{}}
	d := &Data{NextUserID: 1, NextAppealID: 1, Users: map[int64]*User{}, Matches: map[string]*Match{}, Sessions: map[string]*Session{}}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, d); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if d.Users == nil {
		d.Users = map[int64]*User{}
	}
	if d.Matches == nil {
		d.Matches = map[string]*Match{}
	}
	if d.Sessions == nil {
		d.Sessions = map[string]*Session{}
	}
	s.d = d
	for _, u := range d.Users {
		s.byDis[u.DiscordID] = u
	}
	return s, nil
}

// flushLocked escribe a disco si hay cambios. Llamar con s.mu tomado.
func (s *Store) flushLocked() error {
	if !s.dirty {
		return nil
	}
	b, err := json.Marshal(s.d)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked()
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ID corto y legible para las partidas (sin 0/O/1/I).
func randCode(n int) string {
	const ch = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = ch[int(b[i])%len(ch)]
	}
	return string(b)
}
