package main

import (
	"github.com/PretendoNetwork/nex-go/v2/types"
	mc "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/constants"
	mm "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/types"
	"strings"
	"time"
)

// All mutable state is guarded by mmMu. The flag is immutable after startup.
var qEnabled bool
var qHosts = map[uint64]time.Time{}

type qOffer struct {
	host, guest     uint64
	until, reserved time.Time
}

func qCode(s string) bool {
	return qEnabled && (strings.EqualFold(s, "QMAKE") || strings.EqualFold(s, "QPLAY"))
}
func qPublic(a *arena) bool {
	s := &a.session
	return !a.autoMatch && s.GameMode == 7 && s.MaximumParticipants == 2 &&
		len(a.participants) == 1 && a.participants[0] == uint64(s.OwnerPID) &&
		s.HostPID == s.OwnerPID && bool(s.OpenParticipation) &&
		!bool(s.UserPasswordEnabled) && !bool(s.SystemPasswordEnabled) && len(s.UserPassword) == 0 &&
		s.MatchmakeSystemType == mc.MatchmakeSystemTypeAnybody &&
		(s.ParticipationPolicy == mc.ParticipationPolicyOpenParticipation || s.ParticipationPolicy == mc.ParticipationPolicyAnybody)
}
func qRegister(a *arena, pid uint64, systemProtected bool, now time.Time) {
	if !qEnabled {
		return
	}
	deadline := qHosts[pid]
	delete(qHosts, pid)
	if pid == 0 || !now.Before(deadline) {
		return
	}
	if systemProtected || !qPublic(a) || uint64(a.session.OwnerPID) != pid {
		logf("QPLAY", "38 fuera de cola: modo=%d plazas=%d política=%d sistema=%d", a.session.GameMode, a.session.MaximumParticipants, a.session.ParticipationPolicy, a.session.MatchmakeSystemType)
		return
	}
	a.offer = qOffer{host: pid, until: now.Add(5 * time.Minute)}
	logf("QPLAY", "38 oferta registrada sala=%d", a.session.ID)
}
func (a *arena) qActive(now time.Time) bool {
	if !qEnabled || a.offer.host == 0 {
		return false
	}
	if !now.Before(a.offer.until) || !qPublic(a) || a.offer.host != uint64(a.session.OwnerPID) {
		a.offer = qOffer{}
		return false
	}
	if !now.Before(a.offer.reserved) {
		a.offer.guest = 0
	}
	return true
}
func (a *arena) qAllows(pid uint64, now time.Time) bool {
	return !a.qActive(now) || pid == a.offer.guest && pid != 0
}
func qLeave(pid uint64) {
	if !qEnabled {
		return
	}
	delete(qHosts, pid)
	for _, a := range arenas {
		if a.offer.guest == pid {
			a.offer.guest = 0
		}
		if a.offer.host == pid {
			a.offer = qOffer{}
		}
	}
}
func qLookup(pid uint64, code string, now time.Time) []mm.MatchmakeSession {
	mmMu.Lock()
	defer mmMu.Unlock()
	if !qCode(code) || pid == 0 {
		return nil
	}
	for p, d := range qHosts {
		if !now.Before(d) {
			delete(qHosts, p)
		}
	}
	var best *arena
	for _, a := range arenas {
		for _, p := range a.participants {
			if p == pid {
				return nil
			}
		}
		if !a.qActive(now) {
			continue
		}
		if a.offer.guest == pid {
			best = a
			continue
		}
		if a.offer.guest != 0 || best != nil && best.offer.guest == pid {
			continue
		}
		if best == nil || a.session.ID < best.session.ID {
			best = a
		}
	}
	if strings.EqualFold(code, "QMAKE") {
		if best != nil && best.offer.guest == pid {
			best.offer.guest = 0
		}
		qHosts[pid] = now.Add(90 * time.Second)
		logf("QPLAY", "56 QMAKE activo 90s")
		return nil
	}
	delete(qHosts, pid)
	if best == nil {
		logf("QPLAY", "56 sin oferta")
		return nil
	}
	if best.offer.guest == 0 {
		best.offer.guest = pid
		best.offer.reserved = now.Add(45 * time.Second)
		if best.offer.reserved.After(best.offer.until) {
			best.offer.reserved = best.offer.until
		}
	}
	s := best.snapshot()
	s.SessionKey = types.NewBuffer(nil)
	s.UserPassword = types.NewString("")
	logf("QPLAY", "56 reserva sala=%d", s.ID)
	return []mm.MatchmakeSession{s}
}
