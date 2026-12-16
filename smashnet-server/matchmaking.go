package main

// In-memory matchmaking (Battle Arenas / "salas").
//
// Gatherings live only in memory: they disappear when the server restarts, which is fine for
// arenas (Nintendo's own ones die with the host anyway). The behaviour follows
// PretendoNetwork/nex-protocols-common-go (AGPL-3.0) — session creation, joins, participation
// notifications — re-implemented without a database.

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PretendoNetwork/nex-go/v2"
	"github.com/PretendoNetwork/nex-go/v2/constants"
	"github.com/PretendoNetwork/nex-go/v2/types"
	mm_constants "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/constants"
	mm_types "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/types"
	notifications "github.com/PretendoNetwork/nex-protocols-go/v2/notifications"
	notif_constants "github.com/PretendoNetwork/nex-protocols-go/v2/notifications/constants"
	notif_types "github.com/PretendoNetwork/nex-protocols-go/v2/notifications/types"
)

const (
	protoMatchMaking        = 21
	protoMatchMakingExt     = 50
	protoMatchmakeExtension = 109
)

type arena struct {
	offer        qOffer
	session      mm_types.MatchmakeSession
	participants []uint64 // in join order; the first one is the original creator
	autoMatch    bool     // true for Quickplay sessions (auto-matched, not shown in the arena list)
}

var (
	mmMu        sync.Mutex
	arenas      = map[uint32]*arena{}
	nextGID     atomic.Uint32
	outgoingCID atomic.Uint32
)

func init() {
	// Gathering IDs start high, like Nintendo's (small IDs might be why Smash shows no arena ID).
	nextGID.Store(300000000)

	add := func(proto uint16, method uint32, h rawHandler) { rawHandlers[methodKey{proto, method}] = h }

	// ---------------- MatchmakeExtension (109)
	add(protoMatchmakeExtension, 38, mmCreateMatchmakeSessionWithParam)
	add(protoMatchmakeExtension, 39, mmJoinMatchmakeSessionWithParam)
	add(protoMatchmakeExtension, 40, mmAutoMatchmakeWithParam) // Quickplay
	add(protoMatchmakeExtension, 1, mmSetParticipation(false)) // CloseParticipation
	add(protoMatchmakeExtension, 2, mmSetParticipation(true))  // OpenParticipation
	add(protoMatchmakeExtension, 4, mmBrowseMatchmakeSession)
	add(protoMatchmakeExtension, 11, mmUpdateApplicationBuffer)
	add(protoMatchmakeExtension, 12, mmUpdateMatchmakeSessionAttribute)
	add(protoMatchmakeExtension, 31, mmGetSimplePlayingSession)
	add(protoMatchmakeExtension, 34, mmUpdateProgressScore)
	add(protoMatchmakeExtension, 41, mmFindMatchmakeSessionByGatheringIDDetail)
	add(protoMatchmakeExtension, 52, mmBrowseMatchmakeSessionNoHolderNoResultRange)
	add(protoMatchmakeExtension, 51, mmFindMatchmakeSessionByParticipant)
	add(protoMatchmakeExtension, 44, mmUpdateMatchmakeSessionPart)
	add(protoMatchmakeExtension, 55, mmSSBU55)
	add(protoMatchmakeExtension, 56, mmSSBU56)

	// ---------------- MatchMaking (21)
	add(protoMatchMaking, 2, mmUnregisterGathering)
	add(protoMatchMaking, 3, mmUnregisterGatherings)
	add(protoMatchMaking, 40, mmUpdateSessionHostV1)
	add(protoMatchMaking, 41, mmGetSessionURLs)
	add(protoMatchMaking, 42, mmUpdateSessionHost)
	add(protoMatchMaking, 44, mmMigrateGatheringOwnership)

	// ---------------- MatchMakingExt (50)
	add(protoMatchMakingExt, 1, mmEndParticipation)
}

// ---------------------------------------------------------------- helpers

func streamIn(ep *nex.PRUDPEndPoint, b []byte) *nex.ByteStreamIn {
	return nex.NewByteStreamIn(b, ep.LibraryVersions(), ep.ByteStreamSettings())
}

func streamOut(ep *nex.PRUDPEndPoint) *nex.ByteStreamOut {
	return nex.NewByteStreamOut(ep.LibraryVersions(), ep.ByteStreamSettings())
}

func callerPID(packet nex.PacketInterface) uint64 {
	if c, ok := packet.Sender().(*nex.PRUDPConnection); ok {
		return uint64(c.PID())
	}
	return 0
}

// dumpParams saves the full parameters of a call we couldn't parse, so they can be studied.
func dumpParams(what string, params []byte, err error) {
	name := filepath.Join(cfg.DataDir, "fallo-"+what+"-"+time.Now().Format("150405")+".hex")
	os.WriteFile(name, []byte(hex.EncodeToString(params)+"\n"), 0o644)
	logf("ERROR", "No pude leer %s: %v (parámetros completos guardados en %s)", what, err, name)
}

func voidOK() ([]byte, uint32) { return []byte{}, 0 }

func boolOK(ep *nex.PRUDPEndPoint, v bool) ([]byte, uint32) {
	out := streamOut(ep)
	types.NewBool(v).WriteTo(out)
	return out.Bytes(), 0
}

func sendNotification(ep *nex.PRUDPEndPoint, event notif_types.NotificationEvent, targets []uint64) {
	// Adapted from nex-protocols-common-go globals.SendNotificationEvent (AGPL-3.0).
	body := streamOut(ep)
	event.WriteTo(body)

	req := nex.NewRMCRequest(ep)
	req.ProtocolID = notifications.ProtocolID
	req.CallID = outgoingCID.Add(1)
	req.MethodID = notifications.MethodProcessNotificationEvent
	req.Parameters = body.Bytes()
	payload := req.Bytes()

	for _, pid := range targets {
		target := ep.FindConnectionByPID(pid)
		if target == nil {
			continue
		}
		pkt, err := nex.NewPRUDPPacketLite(ep.Server, target, nil)
		if err != nil {
			continue
		}
		pkt.SetType(constants.DataPacket)
		pkt.AddFlag(constants.PacketFlagNeedsAck)
		pkt.AddFlag(constants.PacketFlagReliable)
		pkt.SetSourceVirtualPortStreamType(target.StreamType)
		pkt.SetSourceVirtualPortStreamID(ep.StreamID)
		pkt.SetDestinationVirtualPortStreamType(target.StreamType)
		pkt.SetDestinationVirtualPortStreamID(target.StreamID)
		pkt.SetPayload(payload)
		ep.Server.Send(pkt)
	}
}

func participationEvent(source uint64, sub notif_constants.ParticipationEvents, gid uint32, who uint64, msg string, count int) notif_types.NotificationEvent {
	ev := notif_types.NewNotificationEvent()
	ev.PIDSource = types.NewPID(source)
	ev.Type = notif_constants.NotificationCategoryParticipationEvent.Build(sub)
	ev.Param1 = types.NewUInt64(uint64(gid))
	ev.Param2 = types.NewUInt64(who)
	ev.StrParam = types.NewString(msg)
	ev.Param3 = types.NewUInt64(uint64(count))
	return ev
}

func simpleEvent(source uint64, cat notif_constants.NotificationCategory, p1, p2 uint64) notif_types.NotificationEvent {
	ev := notif_types.NewNotificationEvent()
	ev.PIDSource = types.NewPID(source)
	ev.Type = cat.Build()
	ev.Param1 = types.NewUInt64(p1)
	ev.Param2 = types.NewUInt64(p2)
	return ev
}

func notifyAllParticipants(a *arena) bool {
	f := a.session.Flags
	return f.HasFlag(mm_constants.GatheringFlagNotifyParticipationEventsToAllParticipants) ||
		f.HasFlag(mm_constants.GatheringFlagNotifyParticipationEventsToAllParticipantsReproducibly)
}

func (a *arena) others(pid uint64) []uint64 {
	out := make([]uint64, 0, len(a.participants))
	for _, p := range a.participants {
		if p != pid {
			out = append(out, p)
		}
	}
	return out
}

func (a *arena) snapshot() mm_types.MatchmakeSession {
	s := a.session.Copy().(mm_types.MatchmakeSession)
	s.ParticipationCount = types.NewUInt32(uint32(len(a.participants)))
	return s
}

func writeSession(ep *nex.PRUDPEndPoint, s mm_types.MatchmakeSession) ([]byte, uint32) {
	out := streamOut(ep)
	s.WriteTo(out)
	return out.Bytes(), 0
}

// leaveAllArenas removes a player from every arena (disconnects, or before creating a new one).
func leaveAllArenas(ep *nex.PRUDPEndPoint, pid uint64, reason notif_constants.ParticipationEvents) {
	mmMu.Lock()
	defer mmMu.Unlock()
	for gid, a := range arenas {
		if slices.Contains(a.participants, pid) {
			removeParticipantLocked(ep, gid, a, pid, reason, "")
		}
	}
}

// removeParticipantLocked must be called with mmMu held.
func removeParticipantLocked(ep *nex.PRUDPEndPoint, gid uint32, a *arena, pid uint64, reason notif_constants.ParticipationEvents, msg string) {
	a.participants = slices.DeleteFunc(a.participants, func(p uint64) bool { return p == pid })

	if len(a.participants) == 0 {
		delete(arenas, gid)
		logf("SALA", "Sala %d cerrada (sin jugadores)", gid)
		return
	}

	owner := uint64(a.session.OwnerPID)
	targets := []uint64{owner}
	if notifyAllParticipants(a) || pid == owner {
		targets = a.participants
	}
	sendNotification(ep, participationEvent(pid, reason, gid, pid, msg, len(a.participants)), targets)

	// The owner left: hand the arena to the next player in line.
	if pid == owner {
		newOwner := a.participants[0]
		a.session.OwnerPID = types.NewPID(newOwner)
		sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryOwnershipChangeEvent, uint64(gid), newOwner), a.participants)
		logf("SALA", "Sala %d: el dueño se fue, nuevo dueño %s", gid, pidString(newOwner))
	}
	if uint64(a.session.HostPID) == pid {
		a.session.HostPID = a.session.OwnerPID
		sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryHostChangeEvent, uint64(gid), uint64(a.session.HostPID)), a.participants)
	}
	logf("SALA", "Sala %d: sale %s (quedan %d)", gid, pidString(pid), len(a.participants))
}

// ---------------------------------------------------------------- MatchmakeExtension

func mmCreateMatchmakeSessionWithParam(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	param := mm_types.NewCreateMatchmakeSessionParam()
	if err := param.ExtractFrom(streamIn(ep, params)); err != nil {
		dumpParams("CreateMatchmakeSessionWithParam", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	pid := callerPID(packet)
	leaveAllArenas(ep, pid, notif_constants.ParticipationEventsEndParticipation)
	return createArena(ep, pid, param.SourceMatchmakeSession, param.AdditionalParticipants, string(param.JoinMessage), false)
}

// createArena builds a new gathering from a source session and returns its snapshot as the
// RMC response. autoMatch marks it as a Quickplay session (poolable by method 40, hidden from
// the Battle Arenas list). Shared by CreateMatchmakeSessionWithParam (38) and
// AutoMatchmakeWithParam (40) so both paths behave identically.
func createArena(ep *nex.PRUDPEndPoint, pid uint64, source mm_types.MatchmakeSession, additional types.List[types.PID], joinMsg string, autoMatch bool) ([]byte, uint32) {
	s := source.Copy().(mm_types.MatchmakeSession)
	gid := nextGID.Add(1)
	s.ID = types.NewUInt32(gid)
	s.OwnerPID = types.NewPID(pid)
	s.HostPID = types.NewPID(pid)
	s.StartedTime = types.NewDateTime(0).Now()
	key := make([]byte, 32)
	rand.Read(key)
	s.SessionKey = types.NewBuffer(key)
	s.UserPasswordEnabled = types.NewBool(len(s.UserPassword) > 0)
	s.SystemPasswordEnabled = types.NewBool(false)
	// Pretendo found games expect these matchmake params on created sessions.
	if s.MatchmakeParam.Params == nil {
		s.MatchmakeParam.Params = types.NewMap[types.String, types.Variant]()
	}
	sr := types.NewVariant()
	sr.TypeID = 3
	sr.Type = types.NewBool(true)
	s.MatchmakeParam.Params["@SR"] = sr
	gir := types.NewVariant()
	gir.TypeID = 1
	gir.Type = types.NewInt64(3)
	s.MatchmakeParam.Params["@GIR"] = gir

	a := &arena{participants: []uint64{pid}, autoMatch: autoMatch}
	mmMu.Lock()
	s.CodeWord = types.NewString(newArenaCodeLocked())
	a.session = s
	for _, extra := range additional {
		if uint64(extra) != pid {
			a.participants = append(a.participants, uint64(extra))
		}
	}
	qRegister(a, pid, bool(source.SystemPasswordEnabled), time.Now())
	arenas[gid] = a
	snap := a.snapshot()
	everyone := slices.Clone(a.participants)
	notifyAll := notifyAllParticipants(a)
	mmMu.Unlock()

	// With NotifyParticipationEventsToAllParticipants(Reproducibly) — Smash uses 0x800 — the
	// creator itself must get a "participate" event for its own entry (as Pretendo does).
	// Smash waits ~10 s for it after creating an arena and gives up otherwise. Sent just
	// after the RMC response so the client already knows the gathering ID.
	if notifyAll {
		go func() {
			time.Sleep(150 * time.Millisecond)
			for _, p := range everyone {
				sendNotification(ep, participationEvent(pid, notif_constants.ParticipationEventsParticipate, gid, p, joinMsg, len(everyone)), everyone)
			}
			logf("SALA", "Sala %d: aviso de entrada enviado al creador", gid)
		}()
	}

	kind := "Sala"
	if autoMatch {
		kind = "Quickplay"
	}
	logf("SALA", "¡%s %d (ID %s) creada por %s! modo=%d máx=%d abierta=%v contraseña=%v",
		kind, gid, string(s.CodeWord), pidString(pid), s.GameMode, s.MaximumParticipants, bool(s.OpenParticipation), bool(s.UserPasswordEnabled))
	return writeSession(ep, snap)
}

// mmAutoMatchmakeWithParam is MatchmakeExtension 40 (AutoMatchmakeWithParam_Postpone): Smash's
// Quickplay. It looks for an open Quickplay session with room that matches the requested game
// mode and joins the caller to it; if none exists, it creates one and the caller becomes the
// host. Either way it returns a single MatchmakeSession, like methods 38/39.
func mmAutoMatchmakeWithParam(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	param := mm_types.NewAutoMatchmakeParam()
	if err := param.ExtractFrom(streamIn(ep, params)); err != nil {
		dumpParams("AutoMatchmakeWithParam", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	pid := callerPID(packet)
	leaveAllArenas(ep, pid, notif_constants.ParticipationEventsEndParticipation)

	if snap, ok := autoJoin(ep, pid, param); ok {
		return writeSession(ep, snap)
	}
	// Nobody waiting with the same mode → become the host of a new Quickplay session.
	return createArena(ep, pid, param.SourceMatchmakeSession, param.AdditionalParticipants, string(param.JoinMessage), true)
}

// autoJoin finds an open Quickplay session matching the caller's game mode and joins them.
// Returns the joined session snapshot and true on success, or false if none matched.
func autoJoin(ep *nex.PRUDPEndPoint, pid uint64, param mm_types.AutoMatchmakeParam) (mm_types.MatchmakeSession, bool) {
	wantMode := uint32(param.SourceMatchmakeSession.GameMode)

	mmMu.Lock()
	defer mmMu.Unlock()
	gids := make([]uint32, 0, len(arenas))
	for gid := range arenas {
		gids = append(gids, gid)
	}
	slices.Sort(gids) // oldest first, so players pool into the same session
	for _, gid := range gids {
		a := arenas[gid]
		if !a.autoMatch {
			continue // only pool into Quickplay sessions, never private Battle Arenas
		}
		if !bool(a.session.OpenParticipation) || len(a.participants) >= int(a.session.MaximumParticipants) || slices.Contains(a.participants, pid) {
			continue
		}
		if uint32(a.session.GameMode) != wantMode {
			continue // keep different rule sets apart
		}

		old := slices.Clone(a.participants)
		a.participants = append(a.participants, pid)
		targets := []uint64{uint64(a.session.OwnerPID)}
		if notifyAllParticipants(a) {
			targets = a.participants
		}
		msg := string(param.JoinMessage)
		sendNotification(ep, participationEvent(pid, notif_constants.ParticipationEventsParticipate, gid, pid, msg, len(a.participants)), targets)
		if a.session.Flags.HasFlag(mm_constants.GatheringFlagNotifyParticipationEventsToAllParticipantsReproducibly) {
			for _, o := range old {
				sendNotification(ep, participationEvent(pid, notif_constants.ParticipationEventsParticipate, gid, o, msg, len(a.participants)), []uint64{pid})
			}
		}
		snap := a.snapshot()
		logf("SALA", "Quickplay: %s emparejado en la sala %d (%d/%d)", pidString(pid), gid, len(a.participants), int(a.session.MaximumParticipants))
		return snap, true
	}
	return mm_types.MatchmakeSession{}, false
}

func mmJoinMatchmakeSessionWithParam(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	param := mm_types.NewJoinMatchmakeSessionParam()
	if err := param.ExtractFrom(streamIn(ep, params)); err != nil {
		dumpParams("JoinMatchmakeSessionWithParam", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	pid := callerPID(packet)
	gid := uint32(param.GID)

	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[gid]
	if !ok {
		logf("SALA", "%s intenta unirse a la sala %d, que no existe", pidString(pid), gid)
		return nil, nex.ResultCodes.RendezVous.SessionVoid
	}
	alreadyIn := slices.Contains(a.participants, pid)
	if param.JoinMatchmakeSessionBehavior == mm_constants.JoinMatchmakeSessionBehaviorImAlreadyJoined {
		if !alreadyIn {
			return nil, nex.ResultCodes.RendezVous.NotParticipatedGathering
		}
		return writeSession(ep, a.snapshot())
	}
	if alreadyIn {
		return nil, nex.ResultCodes.RendezVous.AlreadyParticipatedGathering
	}
	if !bool(a.session.OpenParticipation) {
		return nil, nex.ResultCodes.RendezVous.SessionClosed
	}
	if bool(a.session.UserPasswordEnabled) && string(param.StrUserPassword) != string(a.session.UserPassword) {
		return nil, nex.ResultCodes.RendezVous.InvalidPassword
	}
	if !a.qAllows(pid, time.Now()) {
		return nil, nex.ResultCodes.RendezVous.SessionFull
	}
	newcomers := []uint64{pid}
	for _, extra := range param.AdditionalParticipants {
		if !slices.Contains(a.participants, uint64(extra)) && uint64(extra) != pid {
			newcomers = append(newcomers, uint64(extra))
		}
	}
	if len(a.participants)+len(newcomers) > int(a.session.MaximumParticipants) {
		return nil, nex.ResultCodes.RendezVous.SessionFull
	}
	if a.offer.host != 0 {
		logf("QPLAY", "39 entrada confirmada sala=%d", gid)
		a.offer = qOffer{}
	}
	old := slices.Clone(a.participants)
	a.participants = append(a.participants, newcomers...)

	targets := []uint64{uint64(a.session.OwnerPID)}
	if notifyAllParticipants(a) {
		targets = a.participants
	}
	for _, p := range newcomers {
		sendNotification(ep, participationEvent(pid, notif_constants.ParticipationEventsParticipate, gid, p, string(param.JoinMessage), len(a.participants)), targets)
		if a.session.Flags.HasFlag(mm_constants.GatheringFlagNotifyParticipationEventsToAllParticipantsReproducibly) {
			for _, o := range old {
				sendNotification(ep, participationEvent(pid, notif_constants.ParticipationEventsParticipate, gid, o, string(param.JoinMessage), len(a.participants)), []uint64{p})
			}
		}
	}
	logf("SALA", "%s se une a la sala %d (%d/%d)", pidString(pid), gid, len(a.participants), a.session.MaximumParticipants)
	return writeSession(ep, a.snapshot())
}

func mmSetParticipation(open bool) rawHandler {
	return func(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
		var gid types.UInt32
		if err := gid.ExtractFrom(streamIn(ep, params)); err != nil {
			return nil, nex.ResultCodes.Core.InvalidArgument
		}
		mmMu.Lock()
		defer mmMu.Unlock()
		a, ok := arenas[uint32(gid)]
		if !ok {
			return nil, nex.ResultCodes.RendezVous.SessionVoid
		}
		if uint64(a.session.OwnerPID) != callerPID(packet) {
			return nil, nex.ResultCodes.RendezVous.PermissionDenied
		}
		a.session.OpenParticipation = types.NewBool(open)
		logf("SALA", "Sala %d: participación %s", uint32(gid), map[bool]string{true: "abierta", false: "cerrada"}[open])
		return voidOK()
	}
}

func mmBrowseMatchmakeSession(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	criteria := mm_types.NewMatchmakeSessionSearchCriteria()
	if err := criteria.ExtractFrom(in); err != nil {
		dumpParams("BrowseMatchmakeSession", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	rr := types.NewResultRange()
	if err := rr.ExtractFrom(in); err != nil {
		rr.Length = types.NewUInt32(100)
	}
	sessions := browseArenas(callerPID(packet), criteria, uint32(rr.Offset), uint32(rr.Length))

	// Each result is wrapped in a GatheringHolder (AnyDataHolder), as NEX expects.
	result := types.NewList[mm_types.GatheringHolder]()
	for _, snap := range sessions {
		holder := mm_types.NewGatheringHolder()
		holder.Object = snap.Copy().(mm_types.GatheringInterface)
		result = append(result, holder)
	}
	out := streamOut(ep)
	result.WriteTo(out)
	return out.Bytes(), 0
}

// MatchmakeExtension 52: BrowseMatchmakeSessionNoHolderNoResultRange. Smash uses it for
// "Browse public arenas": only the search criteria in, a plain List<MatchmakeSession> out.
func mmBrowseMatchmakeSessionNoHolderNoResultRange(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	criteria := mm_types.NewMatchmakeSessionSearchCriteria()
	if err := criteria.ExtractFrom(streamIn(ep, params)); err != nil {
		dumpParams("BrowseMatchmakeSessionNoHolderNoResultRange", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	offset, length := uint32(0), uint32(100)
	if criteria.ResultRange.Length > 0 {
		offset, length = uint32(criteria.ResultRange.Offset), uint32(criteria.ResultRange.Length)
	}
	sessions := browseArenas(callerPID(packet), criteria, offset, length)
	logf("BUSCA", "52 modo=%q atributos=%v resultados=%d", string(criteria.GameMode), criteria.Attribs, len(sessions))
	result := types.NewList[mm_types.MatchmakeSession]()
	result = append(result, sessions...)
	out := streamOut(ep)
	result.WriteTo(out)
	return out.Bytes(), 0
}

// browseArenas returns copies of the arenas a player may join that match the criteria.
// By default only the arena ID (codeword) and the "no password" option are honoured, as in
// v0.14. The game-mode/attribute filter is an experiment behind -strict-search: we don't yet
// know what Smash's search attributes mean, so it must not change normal searches by default.
var strictSearch bool

func browseArenas(pid uint64, criteria mm_types.MatchmakeSessionSearchCriteria, offset, length uint32) []mm_types.MatchmakeSession {
	code := strings.ToUpper(strings.TrimSpace(string(criteria.CodeWord)))
	if length == 0 || length > 100 {
		length = 100
	}

	mmMu.Lock()
	gids := make([]uint32, 0, len(arenas))
	for gid := range arenas {
		gids = append(gids, gid)
	}
	slices.Sort(gids)
	var found []mm_types.MatchmakeSession
	skipped := uint32(0)
	for _, gid := range gids {
		a := arenas[gid]
		if a.qActive(time.Now()) && a.offer.host != pid && (code == "" || a.offer.guest != pid) {
			continue
		}
		if a.autoMatch {
			continue // Quickplay sessions are matched automatically, not listed
		}
		if strictSearch && !matchesSearch(a.session, criteria) {
			continue
		}
		if code != "" && strings.ToUpper(string(a.session.CodeWord)) != code {
			continue
		}
		if !bool(a.session.OpenParticipation) || len(a.participants) >= int(a.session.MaximumParticipants) || slices.Contains(a.participants, pid) {
			continue
		}
		if bool(criteria.ExcludeUserPasswordSet) && bool(a.session.UserPasswordEnabled) {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		if uint32(len(found)) >= length {
			break
		}
		snap := a.snapshot()
		snap.SessionKey = types.NewBuffer(nil) // never leak the key or password in searches
		snap.UserPassword = types.NewString("")
		found = append(found, snap)
	}
	mmMu.Unlock()

	if code != "" {
		logf("SALA", "%s busca la sala con ID %s: %d encontrada(s)", pidString(pid), code, len(found))
	} else {
		logf("SALA", "%s busca salas: %d encontradas", pidString(pid), len(found))
	}
	return found
}

// mmUpdateMatchmakeSessionPart is MatchmakeExtension 44 (UpdateMatchmakeSessionPart): the host
// updates part of its session (which fields are set is given by ModificationFlag). Smash's
// Quickplay uses this to finalise the session when a match is made (closing participation,
// stamping the started time, etc.); without it the host could never close the deal and the
// joiners ended up stuck at "unstable network connection". Battle Arenas don't rely on it
// because the host drives the room by hand. Returns nothing.
func mmUpdateMatchmakeSessionPart(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	param := mm_types.NewUpdateMatchmakeSessionParam()
	if err := param.ExtractFrom(streamIn(ep, params)); err != nil {
		dumpParams("UpdateMatchmakeSessionPart", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	gid := uint32(param.GID)
	pid := callerPID(packet)

	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[gid]
	if !ok {
		logf("SALA", "%s actualiza la sala %d, que no existe", pidString(pid), gid)
		return nil, nex.ResultCodes.RendezVous.SessionVoid
	}

	f := param.ModificationFlag
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagAttributes) {
		a.session.Attributes = param.Attributes
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagOpenParticipation) {
		a.session.OpenParticipation = param.OpenParticipation
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagApplicationBuffer) {
		a.session.ApplicationBuffer = param.ApplicationBuffer
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagProgressScore) {
		a.session.ProgressScore = param.ProgressScore
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagMatchmakeParam) {
		a.session.MatchmakeParam = param.MatchmakeParam
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagStartedTime) {
		a.session.StartedTime = param.StartedTime
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagUserPassword) {
		a.session.UserPassword = param.UserPassword
		a.session.UserPasswordEnabled = types.NewBool(len(param.UserPassword) > 0)
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagGameMode) {
		a.session.GameMode = param.GameMode
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagDescription) {
		a.session.Description = param.Description
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagMinParticipants) {
		a.session.MinimumParticipants = param.MinParticipants
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagMaxParticipants) {
		a.session.MaximumParticipants = param.MaxParticipants
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagMatchmakeSystemType) {
		a.session.MatchmakeSystemType = param.MatchmakeSystemType
	}
	if f.HasFlag(mm_constants.MatchmakeSessionModificationFlagCodeword) {
		if !qCode(strings.TrimSpace(string(param.Codeword))) {
			a.session.CodeWord = param.Codeword
		}
	}
	logf("SALA", "Sala %d actualizada por %s [%s]", gid, pidString(pid), f.String())
	return voidOK()
}

func mmFindMatchmakeSessionByGatheringIDDetail(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	var gid types.UInt32
	if err := gid.ExtractFrom(streamIn(ep, params)); err != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[uint32(gid)]
	if !ok {
		logf("SALA", "%s busca la sala %d: no existe", pidString(callerPID(packet)), uint32(gid))
		return nil, nex.ResultCodes.RendezVous.SessionVoid
	}
	logf("SALA", "%s consulta la sala %d", pidString(callerPID(packet)), uint32(gid))
	return writeSession(ep, a.snapshot())
}

func mmUpdateApplicationBuffer(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	buf := types.NewBuffer(nil)
	if gid.ExtractFrom(in) != nil || buf.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	defer mmMu.Unlock()
	if a, ok := arenas[uint32(gid)]; ok {
		a.session.ApplicationBuffer = buf
		return voidOK()
	}
	return nil, nex.ResultCodes.RendezVous.SessionVoid
}

func mmUpdateMatchmakeSessionAttribute(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	attribs := types.NewList[types.UInt32]()
	if gid.ExtractFrom(in) != nil || attribs.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	defer mmMu.Unlock()
	if a, ok := arenas[uint32(gid)]; ok {
		a.session.Attributes = attribs
		return voidOK()
	}
	return nil, nex.ResultCodes.RendezVous.SessionVoid
}

func mmUpdateProgressScore(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	var score types.UInt8
	if gid.ExtractFrom(in) != nil || score.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	defer mmMu.Unlock()
	if a, ok := arenas[uint32(gid)]; ok {
		a.session.ProgressScore = score
	}
	return voidOK()
}

func mmGetSimplePlayingSession(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	// Used to show what friends are playing. No friends system yet: empty list.
	out := streamOut(ep)
	out.WriteUInt32LE(0)
	return out.Bytes(), 0
}

// ---------------------------------------------------------------- MatchMaking

func mmUnregisterGathering(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	var gid types.UInt32
	if err := gid.ExtractFrom(streamIn(ep, params)); err != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	return boolOK(ep, unregister(ep, uint32(gid), callerPID(packet)))
}

func mmUnregisterGatherings(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	list := types.NewList[types.UInt32]()
	if err := list.ExtractFrom(streamIn(ep, params)); err != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	for _, gid := range list {
		unregister(ep, uint32(gid), callerPID(packet))
	}
	return boolOK(ep, true)
}

func unregister(ep *nex.PRUDPEndPoint, gid uint32, pid uint64) bool {
	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[gid]
	if !ok {
		return gid == 0 // Smash unregisters gathering 0 after a failed create: harmless
	}
	if uint64(a.session.OwnerPID) != pid {
		return false
	}
	sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryGatheringUnregistered, uint64(gid), 0), a.others(pid))
	delete(arenas, gid)
	logf("SALA", "Sala %d eliminada por su dueño", gid)
	return true
}

func mmGetSessionURLs(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	var gid types.UInt32
	if err := gid.ExtractFrom(streamIn(ep, params)); err != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	a, ok := arenas[uint32(gid)]
	var host uint64
	if ok {
		host = uint64(a.session.HostPID)
	}
	mmMu.Unlock()
	if !ok {
		return nil, nex.ResultCodes.RendezVous.SessionVoid
	}

	urls := types.NewList[types.StationURL]()
	if c := ep.FindConnectionByPID(host); c != nil {
		for _, u := range c.StationURLs {
			urls = append(urls, u)
		}
	}
	logf("SALA", "%s pide las direcciones del anfitrión de la sala %d (%d URLs)", pidString(callerPID(packet)), uint32(gid), len(urls))
	out := streamOut(ep)
	urls.WriteTo(out)
	return out.Bytes(), 0
}

func setHost(ep *nex.PRUDPEndPoint, gid uint32, pid uint64, alsoOwner bool) uint32 {
	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[gid]
	if !ok {
		return nex.ResultCodes.RendezVous.SessionVoid
	}
	if !slices.Contains(a.participants, pid) {
		return nex.ResultCodes.RendezVous.PermissionDenied
	}
	a.session.HostPID = types.NewPID(pid)
	if alsoOwner && uint64(a.session.OwnerPID) != pid {
		a.session.OwnerPID = types.NewPID(pid)
		sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryOwnershipChangeEvent, uint64(gid), pid), a.others(pid))
	}
	sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryHostChangeEvent, uint64(gid), pid), a.others(pid))
	logf("SALA", "Sala %d: nuevo anfitrión %s", gid, pidString(pid))
	return 0
}

func mmUpdateSessionHostV1(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	var gid types.UInt32
	if err := gid.ExtractFrom(streamIn(ep, params)); err != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	if code := setHost(ep, uint32(gid), callerPID(packet), false); code != 0 {
		return nil, code
	}
	return voidOK()
}

func mmUpdateSessionHost(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	var migrateOwner types.Bool
	if gid.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	migrateOwner.ExtractFrom(in)
	if code := setHost(ep, uint32(gid), callerPID(packet), bool(migrateOwner)); code != 0 {
		return nil, code
	}
	return voidOK()
}

func mmMigrateGatheringOwnership(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	candidates := types.NewList[types.PID]()
	if gid.ExtractFrom(in) != nil || candidates.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	pid := callerPID(packet)
	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[uint32(gid)]
	if !ok {
		return nil, nex.ResultCodes.RendezVous.SessionVoid
	}
	if uint64(a.session.OwnerPID) != pid {
		return nil, nex.ResultCodes.RendezVous.PermissionDenied
	}
	for _, c := range candidates {
		if slices.Contains(a.participants, uint64(c)) && uint64(c) != pid {
			a.session.OwnerPID = c
			sendNotification(ep, simpleEvent(pid, notif_constants.NotificationCategoryOwnershipChangeEvent, uint64(gid), uint64(c)), a.participants)
			logf("SALA", "Sala %d: dueño cambiado a %s", uint32(gid), pidString(uint64(c)))
			break
		}
	}
	return voidOK()
}

// ---------------------------------------------------------------- MatchMakingExt

func mmEndParticipation(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	var gid types.UInt32
	msg := types.NewString("")
	if gid.ExtractFrom(in) != nil {
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	msg.ExtractFrom(in)
	pid := callerPID(packet)
	mmMu.Lock()
	defer mmMu.Unlock()
	a, ok := arenas[uint32(gid)]
	if !ok || !slices.Contains(a.participants, pid) {
		return boolOK(ep, false)
	}
	removeParticipantLocked(ep, uint32(gid), a, pid, notif_constants.ParticipationEventsEndParticipation, string(msg))
	return boolOK(ep, true)
}

// ---------------------------------------------------------------- arena IDs

// Arena IDs are the 5-character codes shown in the top-right corner of a Battle Arena
// (NEX 4.0 MatchmakeSession.CodeWord). Ambiguous characters are left out.
const arenaCodeChars = "0123456789ABCDEFGHJKLMNPQRSTUVWXY"

func newArenaCodeLocked() string {
	for {
		b := make([]byte, 5)
		rand.Read(b)
		for i := range b {
			b[i] = arenaCodeChars[int(b[i])%len(arenaCodeChars)]
		}
		code := string(b)
		taken := qCode(code)
		for _, a := range arenas {
			if string(a.session.CodeWord) == code {
				taken = true
				break
			}
		}
		if !taken {
			return code
		}
	}
}

// SSBU-only MatchmakeExtension methods 55 and 56 (undocumented anywhere).
//
// 56 is "Enter Arena ID": its parameter is a structure { String arenaID; 8 more bytes }.
// 55 is called by the host with the new gathering ID right after creating an arena, and the
// in-game "ID:" stays blank while it fails, so it most likely hands out the arena ID. Since
// 56 sends the ID inside a structure, 55 answers with the same shape by default:
// structure { String arenaID; UInt64 0 }. -prueba-id selects other shapes for experiments.
var answer55Mode string // "" (structure), "texto", "u32", "u64", "no"

func writeStructure(out *nex.ByteStreamOut, content []byte) {
	out.WriteUInt8(0) // structure version
	out.WriteUInt32LE(uint32(len(content)))
	out.Grow(int64(len(content)))
	out.WriteBytesNext(content)
}

func mmSSBU55(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	gid, err := in.ReadUInt32LE()
	if err != nil {
		dumpParams("SSBU 109/55", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	mmMu.Lock()
	a := arenas[gid]
	code := ""
	if a != nil {
		code = string(a.session.CodeWord)
	}
	mmMu.Unlock()
	if answer55Mode == "no" || a == nil {
		logf("SALA", "Método 55 de la sala %d: sin respuesta", gid)
		return nil, nex.ResultCodes.Core.NotImplemented
	}
	out := streamOut(ep)
	switch answer55Mode {
	case "texto":
		types.NewString(code).WriteTo(out)
	case "u32":
		out.WriteUInt32LE(gid)
	case "u64":
		out.WriteUInt64LE(uint64(gid))
	case "struct-solo":
		inner := streamOut(ep)
		types.NewString(code).WriteTo(inner)
		writeStructure(out, inner.Bytes())
	default:
		inner := streamOut(ep)
		types.NewString(code).WriteTo(inner)
		inner.WriteUInt64LE(0)
		writeStructure(out, inner.Bytes())
	}
	logf("SALA", "Método 55 de la sala %d: le doy el ID %s (formato %q)", gid, code, answer55Mode)
	return out.Bytes(), 0
}

// 56: find an arena by its ID. Answers a List<MatchmakeSession> like method 52.
func mmSSBU56(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	in := streamIn(ep, params)
	if _, err := in.ReadUInt8(); err != nil { // structure version
		dumpParams("SSBU 109/56", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	if _, err := in.ReadUInt32LE(); err != nil { // structure length
		dumpParams("SSBU 109/56", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	code := types.NewString("")
	if err := code.ExtractFrom(in); err != nil {
		dumpParams("SSBU 109/56", params, err)
		return nil, nex.ResultCodes.Core.InvalidArgument
	}
	criteria := mm_types.NewMatchmakeSessionSearchCriteria()
	criteria.CodeWord = code
	var sessions []mm_types.MatchmakeSession
	key := strings.ToUpper(strings.TrimSpace(string(code)))
	if qCode(key) {
		sessions = qLookup(callerPID(packet), key, time.Now())
	} else {
		sessions = browseArenas(callerPID(packet), criteria, 0, 10)
	}
	result := types.NewList[mm_types.MatchmakeSession]()
	result = append(result, sessions...)
	out := streamOut(ep)
	result.WriteTo(out)
	return out.Bytes(), 0
}

// 51: FindMatchmakeSessionByParticipant ("Friends' arenas"). There is no friends service,
// so the answer is always an empty list.
func mmFindMatchmakeSessionByParticipant(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
	out := streamOut(ep)
	out.WriteUInt32LE(0)
	logf("SALA", "%s busca salas de amigos: 0 (no hay lista de amigos)", pidString(callerPID(packet)))
	return out.Bytes(), 0
}

// Apply decimal equality filters. Empty fields and unsupported expressions stay unrestricted.
func matchesSearch(s mm_types.MatchmakeSession, c mm_types.MatchmakeSessionSearchCriteria) bool {
	if mode, err := strconv.ParseUint(string(c.GameMode), 10, 32); err == nil && mode != uint64(s.GameMode) {
		return false
	}
	for i, raw := range c.Attribs {
		if raw == "" {
			continue
		}
		v, err := strconv.ParseUint(string(raw), 10, 32)
		if err == nil && (i >= len(s.Attributes) || v != uint64(s.Attributes[i])) {
			return false
		}
	}
	return true
}
