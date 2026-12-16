package main

import (
	"github.com/PretendoNetwork/nex-go/v2/types"
	mc "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/constants"
	mm "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/types"
	"sync"
	"testing"
	"time"
)

func lab(t *testing.T) time.Time {
	old, hosts, enabled := arenas, qHosts, qEnabled
	t.Cleanup(func() { arenas, qHosts, qEnabled = old, hosts, enabled })
	arenas = map[uint32]*arena{}
	qHosts = map[uint64]time.Time{}
	qEnabled = true
	return time.Now()
}
func sample(id uint32) *arena {
	s := mm.NewMatchmakeSession()
	s.OwnerPID = types.PID(id)
	s.HostPID = s.OwnerPID
	s.ID = types.UInt32(id)
	s.GameMode = 7
	s.MaximumParticipants = 2
	s.OpenParticipation = true
	s.MatchmakeSystemType = mc.MatchmakeSystemTypeAnybody
	s.ParticipationPolicy = mc.ParticipationPolicyOpenParticipation
	s.CodeWord = "ABCD1"
	s.SessionKey = types.NewBuffer([]byte{1})
	return &arena{session: s, participants: []uint64{uint64(id)}}
}
func setupOffer(id uint32, now time.Time) *arena {
	qLookup(uint64(id), "QMAKE", now)
	a := sample(id)
	qRegister(a, uint64(id), false, now)
	arenas[id] = a
	return a
}
func TestQPlayControl(t *testing.T) {
	now := lab(t)
	qEnabled = false
	a := setupOffer(1, now)
	if qCode("QPLAY") || a.offer.host != 0 || len(browseArenas(2, mm.NewMatchmakeSessionSearchCriteria(), 0, 10)) != 1 {
		t.Fatal("off")
	}
	qEnabled = true
	if len(qLookup(2, "QPLAY", now)) != 0 || !a.qAllows(3, now) {
		t.Fatal("normal")
	}
	qLookup(3, "QMAKE", now)
	b := sample(3)
	qRegister(b, 3, false, now.Add(91*time.Second))
	if b.offer.host != 0 {
		t.Fatal("stale opt-in")
	}
}
func TestQPlayExclusions(t *testing.T) {
	now := lab(t)
	for i, change := range []func(*arena){
		func(a *arena) { a.session.UserPassword = "x" },
		func(a *arena) { a.session.UserPasswordEnabled = true },
		func(a *arena) { a.session.MatchmakeSystemType = mc.MatchmakeSystemTypeFriends },
		func(a *arena) { a.session.ParticipationPolicy = mc.ParticipationPolicyInviteOnly },
		func(a *arena) { a.session.ParticipationPolicy = 0 },
		func(a *arena) { a.session.MaximumParticipants = 4 },
		func(a *arena) { a.session.OpenParticipation = false },
		func(a *arena) { a.autoMatch = true },
		func(a *arena) { a.participants = append(a.participants, 9) },
		func(a *arena) { a.session.SystemPasswordEnabled = true },
	} {
		a := sample(1)
		change(a)
		qLookup(1, "QMAKE", now)
		qRegister(a, 1, false, now)
		if a.offer.host != 0 || len(qHosts) != 0 {
			t.Fatal(i)
		}
	}
}
func TestQPlayFlow(t *testing.T) {
	now := lab(t)
	a := setupOffer(1, now)
	if len(browseArenas(2, mm.NewMatchmakeSessionSearchCriteria(), 0, 10)) != 0 || len(qLookup(1, "QPLAY", now)) != 0 {
		t.Fatal("visibility")
	}
	for i := 0; i < 2; i++ {
		r := qLookup(2, "QPLAY", now)
		if len(r) != 1 || r[0].CodeWord != "ABCD1" || len(r[0].SessionKey) != 0 {
			t.Fatal("response")
		}
	}
	if !a.qAllows(2, now) || a.qAllows(3, now) || len(qLookup(3, "QPLAY", now)) != 0 {
		t.Fatal("exclusivity")
	}
	if len(qLookup(3, "QPLAY", now.Add(46*time.Second))) != 1 {
		t.Fatal("expiry")
	}
	qLeave(3)
	if len(qLookup(4, "QPLAY", now.Add(time.Minute))) != 1 {
		t.Fatal("disconnect")
	}
	if a.qActive(now.Add(6 * time.Minute)) {
		t.Fatal("host expiry")
	}
}
func TestQPlayConcurrent(t *testing.T) {
	now := lab(t)
	for i := 1; i <= 50; i++ {
		setupOffer(uint32(i), now)
	}
	var wg sync.WaitGroup
	got := make(chan types.UInt32, 100)
	for i := 101; i <= 200; i++ {
		wg.Add(1)
		go func(p uint64) {
			defer wg.Done()
			if r := qLookup(p, "QPLAY", now); len(r) > 0 {
				got <- r[0].ID
			}
		}(uint64(i))
	}
	wg.Wait()
	close(got)
	seen := map[types.UInt32]bool{}
	for id := range got {
		if seen[id] {
			t.Fatal("duplicate")
		}
		seen[id] = true
	}
	if len(seen) != 50 {
		t.Fatal(len(seen))
	}
}
