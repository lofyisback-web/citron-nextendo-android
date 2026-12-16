package main

import (
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func setup(t *testing.T, elos ...int) (*Ranked, *clock, []int64) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	r := NewRanked(st)
	r.now = c.now
	var ids []int64
	for i, e := range elos {
		id := int64(i + 1)
		st.d.Users[id] = &User{ID: id, Name: string(rune('A' + i)), Elo: e, Role: "player"}
		ids = append(ids, id)
	}
	st.d.NextUserID = int64(len(elos) + 1)
	return r, c, ids
}

func poll(r *Ranked, ids ...int64) {
	for _, id := range ids {
		if q := r.queue[id]; q != nil {
			q.LastPoll = r.now()
		}
	}
}

func matchOf(r *Ranked, uid int64) *Match {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeMatchLocked(uid)
}

func play(t *testing.T, r *Ranked, a, b int64) *Match {
	t.Helper()
	if err := r.JoinQueue(a); err != nil {
		t.Fatal(err)
	}
	if err := r.JoinQueue(b); err != nil {
		t.Fatal(err)
	}
	r.queue[a].Joined = r.now().Add(-time.Second) // a entró primero → a es P1
	r.Matchmake()
	m := matchOf(r, a)
	if m == nil || !m.Has(b) {
		t.Fatalf("no emparejó %d con %d", a, b)
	}
	if err := r.SetArena(m.Host, "ab12c"); err != nil {
		t.Fatal(err)
	}
	if m.Arena != "AB12C" || m.Status != StPlaying {
		t.Fatalf("arena %q estado %s", m.Arena, m.Status)
	}
	return m
}

func TestToleranceAndQueue(t *testing.T) {
	r, c, ids := setup(t, 1000, 1500)
	r.JoinQueue(ids[0])
	r.JoinQueue(ids[1])
	r.Matchmake()
	if matchOf(r, ids[0]) != nil {
		t.Fatal("no debería emparejar 1000 con 1500 al principio")
	}
	for i := 0; i < 70; i++ { // 70 s esperando, preguntando cada segundo
		c.add(time.Second)
		poll(r, ids...)
		r.Matchmake()
	}
	if matchOf(r, ids[0]) == nil {
		t.Fatal("a los 70 s la tolerancia es 600: 500 de diferencia SÍ debería emparejar")
	}
}

func TestToleranceWidens(t *testing.T) {
	r, c, ids := setup(t, 1000, 1300)
	r.JoinQueue(ids[0])
	r.JoinQueue(ids[1])
	for i := 0; i < 40; i++ {
		c.add(time.Second)
		poll(r, ids...)
		r.Matchmake()
		if m := matchOf(r, ids[0]); m != nil {
			if i+1 < 30 {
				t.Fatalf("emparejó demasiado pronto (%d s)", i+1)
			}
			return
		}
	}
	t.Fatal("con 300 de diferencia debería emparejar a los 30 s (tolerancia 350)")
}

func TestStaleQueue(t *testing.T) {
	r, c, ids := setup(t, 1000, 1000)
	r.JoinQueue(ids[0])
	c.add(25 * time.Second) // cerró la pestaña: no pregunta más
	r.JoinQueue(ids[1])
	r.Matchmake()
	if matchOf(r, ids[1]) != nil {
		t.Fatal("no debería emparejar con alguien que se fue")
	}
}

func TestAgreement(t *testing.T) {
	r, _, ids := setup(t, 1000, 1000)
	m := play(t, r, ids[0], ids[1])
	r.Report(ids[0], true)
	if m.Status != StPlaying {
		t.Fatal("con un solo reporte sigue jugando")
	}
	r.Report(ids[1], false)
	if m.Status != StDone || m.Winner != ids[0] || m.How != "acuerdo" {
		t.Fatalf("estado %s ganador %d", m.Status, m.Winner)
	}
	a, b := r.d.Users[ids[0]], r.d.Users[ids[1]]
	if a.Elo != 1016 || b.Elo != 984 || a.Wins != 1 || b.Losses != 1 {
		t.Fatalf("elo %d/%d", a.Elo, b.Elo)
	}
	// puede volver a la cola
	if err := r.JoinQueue(ids[0]); err != nil {
		t.Fatal(err)
	}
}

func TestReportTimeout(t *testing.T) {
	r, c, ids := setup(t, 1000, 1000)
	m := play(t, r, ids[0], ids[1])
	r.Report(ids[1], true)
	c.add(14 * time.Minute)
	r.Tick()
	if m.Status != StPlaying {
		t.Fatal("a los 14 min aún no")
	}
	c.add(2 * time.Minute)
	r.Tick()
	if m.Status != StDone || m.Winner != ids[1] || m.How != "tiempo" {
		t.Fatalf("estado %s ganador %d how %s", m.Status, m.Winner, m.How)
	}
}

func TestDisputeResolveSanction(t *testing.T) {
	r, _, ids := setup(t, 1000, 1000, 1200)
	r.d.Users[ids[2]].Role = "mod"
	m := play(t, r, ids[0], ids[1])
	r.Report(ids[0], true)
	r.Report(ids[1], true)
	if m.Status != StDisputed {
		t.Fatal("los dos dicen que ganaron: disputa")
	}
	if r.d.Users[ids[0]].Elo != 1000 {
		t.Fatal("en disputa no cambian los puntos")
	}
	if err := r.JoinQueue(ids[0]); err != nil {
		t.Fatal("en disputa puede seguir jugando:", err)
	}
	r.LeaveQueue(ids[0])
	if err := r.AddAppeal(ids[0], m.ID, "", "https://clip", "gané 2-0"); err != nil {
		t.Fatal(err)
	}
	if err := r.Resolve(ids[0], m.ID, "p1", true); err == nil {
		t.Fatal("un jugador no puede resolver")
	}
	if err := r.Resolve(ids[2], m.ID, "p1", true); err != nil {
		t.Fatal(err)
	}
	a, b := r.d.Users[ids[0]], r.d.Users[ids[1]]
	if m.Winner != ids[0] || m.Liar != ids[1] || b.Strikes != 1 {
		t.Fatalf("ganador %d mentiroso %d strikes %d", m.Winner, m.Liar, b.Strikes)
	}
	if a.Elo != 1016 || b.Elo != 984-LiarPenalty || m.D2 != -16-LiarPenalty {
		t.Fatalf("elo %d/%d d2 %d", a.Elo, b.Elo, m.D2)
	}
	if err := r.Resolve(ids[2], m.ID, "p2", false); err == nil {
		t.Fatal("no se puede resolver dos veces")
	}
}

func TestDisputeBothSayLost(t *testing.T) {
	r, _, ids := setup(t, 1000, 1000, 1000)
	r.d.Users[ids[2]].Role = "admin"
	m := play(t, r, ids[0], ids[1])
	r.Report(ids[0], false)
	r.Report(ids[1], false)
	r.Resolve(ids[2], m.ID, "p2", true)
	if m.Liar != ids[1] {
		t.Fatalf("si ganó P2 pero dijo «perdí», el que mintió es P2; fue %d", m.Liar)
	}
}

func TestDisputeVoidNoAppeal(t *testing.T) {
	r, c, ids := setup(t, 1000, 1000)
	m := play(t, r, ids[0], ids[1])
	r.Report(ids[0], true)
	r.Report(ids[1], true)
	c.add(25 * time.Hour)
	r.Tick()
	if m.Status != StVoid || m.How != "sin_apelacion" {
		t.Fatalf("estado %s", m.Status)
	}
	// con apelación, espera al equipo
	m2 := play(t, r, ids[0], ids[1])
	r.Report(ids[0], true)
	r.Report(ids[1], true)
	r.AddAppeal(ids[1], m2.ID, "", "", "fue lag")
	c.add(48 * time.Hour)
	r.Tick()
	if m2.Status != StDisputed {
		t.Fatal("con apelación no se anula sola")
	}
}

func TestThreeStrikesBan(t *testing.T) {
	r, _, ids := setup(t, 1000, 1000)
	r.d.Users[ids[0]].Strikes = 3
	if err := r.JoinQueue(ids[0]); err == nil {
		t.Fatal("con 3 strikes no puede jugar ranked")
	}
}

func TestArenaTimeoutAndCancel(t *testing.T) {
	r, c, ids := setup(t, 1000, 1000)
	r.JoinQueue(ids[0])
	r.JoinQueue(ids[1])
	r.Matchmake()
	m := matchOf(r, ids[0])
	guest := m.Other(m.Host)
	if err := r.SetArena(guest, "ABCDE"); err == nil {
		t.Fatal("solo el host pone la arena")
	}
	if err := r.Report(ids[0], true); err == nil {
		t.Fatal("no se puede reportar sin arena")
	}
	c.add(11 * time.Minute)
	r.Tick()
	if m.Status != StCancelled {
		t.Fatal("sin arena en 10 min se cancela")
	}
	r.JoinQueue(ids[0])
	r.JoinQueue(ids[1])
	r.Matchmake()
	m = matchOf(r, ids[0])
	if err := r.Cancel(ids[1]); err != nil || m.Status != StCancelled {
		t.Fatal("se puede cancelar antes de la arena")
	}
}

func TestPersist(t *testing.T) {
	dir := t.TempDir()
	st, _ := OpenStore(dir)
	st.d.Users[1] = &User{ID: 1, DiscordID: "42", Name: "Ana", Elo: 1234}
	st.dirty = true
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	st2, err := OpenStore(dir)
	if err != nil || st2.d.Users[1].Elo != 1234 || st2.byDis["42"] == nil {
		t.Fatal("no se guardó bien", err)
	}
}

func TestCleanArena(t *testing.T) {
	for in, want := range map[string]string{" ab 12c ": "AB12C", "HJK9P": "HJK9P"} {
		if got, ok := cleanArena(in); !ok || got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
	for _, bad := range []string{"", "ab", "<script>", "ABCDEFGHIJ"} {
		if _, ok := cleanArena(bad); ok {
			t.Errorf("%q debería ser inválido", bad)
		}
	}
}

func TestAdminBanAndLog(t *testing.T) {
	r, _, ids := setup(t, 1000, 1000)
	u := r.d.Users[ids[0]]
	u.BanReason = "trampas"
	if err := r.JoinQueue(ids[0]); err == nil {
		t.Fatal("baneado no puede jugar")
	}
	u.BanReason = ""
	if err := r.JoinQueue(ids[0]); err != nil {
		t.Fatal("desbaneado sí puede:", err)
	}
	r.logLocked(r.d.Users[ids[1]], u, "puntos 1000 → 1200")
	if len(r.d.Log) != 1 {
		t.Fatal("no registró")
	}
}
