package main

import (
	"net/http"
	"sync"

	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/PretendoNetwork/nex-go/v2"
	"github.com/PretendoNetwork/nex-go/v2/constants"
	"github.com/PretendoNetwork/nex-go/v2/encryption"
	"github.com/PretendoNetwork/nex-go/v2/types"
	_ "github.com/PretendoNetwork/nex-protocols-go/v2" // registers DataHolder types (AuthenticationInfo…)
	nex_globals "github.com/PretendoNetwork/nex-protocols-go/v2/globals"
	nat_traversal "github.com/PretendoNetwork/nex-protocols-go/v2/nat-traversal"
	notif_constants "github.com/PretendoNetwork/nex-protocols-go/v2/notifications/constants"
	secure_connection "github.com/PretendoNetwork/nex-protocols-go/v2/secure-connection"
	ticket_granting "github.com/PretendoNetwork/nex-protocols-go/v2/ticket-granting"
	ticket_granting_types "github.com/PretendoNetwork/nex-protocols-go/v2/ticket-granting/types"

	"smashnet/internal/nattraversal"
	"smashnet/internal/secureconnection"
)

// Both NEX endpoints live on the same WebSocket server. The Switch supports a secure
// server "at the same address" as the auth server: the station URL then points to
// 0.0.0.1:1 and the client reuses the auth host/port, selecting the endpoint by sid.
const (
	authStreamID   = 1
	secureStreamID = 2
)

var (
	nexServer      *nex.PRUDPServer
	authEndpoint   *nex.PRUDPEndPoint
	secureEndpoint *nex.PRUDPEndPoint

	// Protocols we answer ourselves. Anything else gets logged and a NotImplemented error,
	// so the game fails fast with an error code instead of hanging.
	handledProtocols = map[uint16]bool{
		ticket_granting.ProtocolID:   true,
		secure_connection.ProtocolID: true,
		nat_traversal.ProtocolID:     true,
	}
)

func secureStationURL() string {
	return fmt.Sprintf("prudps:/address=0.0.0.1;port=1;CID=1;PID=%d;sid=%d;stream=10;type=2", pidSecureServer, secureStreamID)
}

func startNEX(certFile, keyFile string) {
	nexServer = nex.NewPRUDPServer()
	nexServer.AccessKey = SmashAccessKey
	nexServer.SessionKeyLength = 32
	nexServer.SetFragmentSize(962)
	nexServer.LibraryVersions.SetDefault(parseLibraryVersion(cfg.NEXVersion))
	// Switch wire format: 64-bit PIDs and versioned Structure headers.
	nexServer.ByteStreamSettings.PIDSize = 8
	nexServer.ByteStreamSettings.UseStructureHeader = true

	// ---------- authentication endpoint ----------
	authEndpoint = nex.NewPRUDPEndPoint(authStreamID)
	// PRUDP-Lite (Switch) payloads travel inside TLS and are not RC4-encrypted.
	authEndpoint.DefaultStreamSettings.EncryptionAlgorithm = encryption.NewDummyEncryption()
	authEndpoint.ServerAccount = authServerAccount
	authEndpoint.AccountDetailsByPID = accountDetailsByPID
	authEndpoint.AccountDetailsByUsername = accountDetailsByUsername

	tg := ticket_granting.NewProtocol()
	tg.SetHandlerValidateAndRequestTicketWithParam(validateAndRequestTicketWithParam)
	tg.SetHandlerValidateAndRequestTicketWithCustomData(validateAndRequestTicketWithCustomData)
	tg.SetHandlerRequestTicket(requestTicket)
	authEndpoint.RegisterServiceProtocol(tg)
	attachCatchAll(authEndpoint, "AUTH")

	// ---------- secure endpoint ----------
	secureEndpoint = nex.NewPRUDPEndPoint(secureStreamID)
	secureEndpoint.DefaultStreamSettings.EncryptionAlgorithm = encryption.NewDummyEncryption()
	secureEndpoint.IsSecureEndPoint = true
	secureEndpoint.ServerAccount = secureServerAccount
	secureEndpoint.AccountDetailsByPID = accountDetailsByPID
	secureEndpoint.AccountDetailsByUsername = accountDetailsByUsername

	sc := secure_connection.NewProtocol()
	secureEndpoint.RegisterServiceProtocol(sc)
	scCommon := secureconnection.NewCommonProtocol(sc)
	scCommon.EnableInsecureRegister()
	// The login itself was already validated by the Kerberos ticket on connect.
	scCommon.ValidateLoginData = func(pid types.PID, loginData types.DataHolder) *nex.Error { return nil }
	logURLs := func(packet nex.PacketInterface, urls types.List[types.StationURL]) {
		for _, u := range urls {
			natf, _ := u.NATFiltering()
			natm, _ := u.NATMapping()
			typ, _ := u.Type()
			logf("SECURE", "  %s declara su dirección: tipo=%d natf=%d natm=%d público=%v", senderPID(packet), typ, natf, natm, u.IsPublic())
		}
		if len(urls) == 0 {
			logf("SECURE", "  %s se registró SIN direcciones", senderPID(packet))
		}
	}
	scCommon.OnAfterRegister = logURLs
	scCommon.OnAfterRegisterEx = func(packet nex.PacketInterface, urls types.List[types.StationURL], _ types.DataHolder) {
		logURLs(packet, urls)
	}
	scCommon.OnAfterReplaceURL = func(packet nex.PacketInterface, target types.StationURL, url types.StationURL) {
		natf, _ := url.NATFiltering()
		natm, _ := url.NATMapping()
		logf("SECURE", "  %s actualiza su dirección (ReplaceURL): natf=%d natm=%d", senderPID(packet), natf, natm)
	}

	nt := nat_traversal.NewProtocol()
	secureEndpoint.RegisterServiceProtocol(nt)
	nattraversal.NewCommonProtocol(nt)

	attachCatchAll(secureEndpoint, "SECURE")

	secureEndpoint.OnConnectionEnded(func(c *nex.PRUDPConnection) {
		logf("SECURE", "Desconectado PID %s", pidString(uint64(c.PID())))
		if c.PID() != 0 {
			mmMu.Lock()
			qLeave(uint64(c.PID()))
			mmMu.Unlock()
			leaveAllArenas(secureEndpoint, uint64(c.PID()), notif_constants.ParticipationEventsDisconnect)
		}
	})
	authEndpoint.OnError(func(err *nex.Error) { logf("AUTH", "error: %s", err.Error()) })
	secureEndpoint.OnError(func(err *nex.Error) { logf("SECURE", "error: %s", err.Error()) })

	// Smash sends PRUDP-Lite packets of type 8 every ~3 s on the secure connection. The type
	// isn't publicly documented; it looks like a keepalive. Acknowledge it if asked to.
	for _, ep := range []*nex.PRUDPEndPoint{authEndpoint, secureEndpoint} {
		ep.RegisterCustomPacketHandler(8, handleType8)
	}

	nexServer.BindPRUDPEndPoint(authEndpoint)
	nexServer.BindPRUDPEndPoint(secureEndpoint)
	authEndpoint.EnableVerboseRMC(cfg.VerboseRMC)
	secureEndpoint.EnableVerboseRMC(cfg.VerboseRMC)

	nex.WebSocketLog = func(format string, args ...any) { logf("WS", format, args...) }
	nex.NonWebSocketHandler = handleOtherHTTPS
	logf("INFO", "NEX (WebSocket+TLS) escuchando en el puerto %d", cfg.NEXPort)
	nexServer.ListenWebSocketSecure(cfg.NEXPort, certFile, keyFile)
}

// rawHandler answers one RMC method directly with a hand-built response body. Used for
// Smash-specific or undocumented methods that nex-protocols-go doesn't model.
type rawHandler func(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) (body []byte, errCode uint32)

type methodKey struct {
	protocol uint16
	method   uint32
}

// SSBU Utility 9 returns a structure of three uint32s. Their semantics
// are undocumented. Zero values are experimental, not measured data.
func utility9Body(out *nex.ByteStreamOut) []byte {
	types.Structure{}.WriteHeaderTo(out, 12)
	for i := 0; i < 3; i++ {
		out.WriteUInt32LE(0)
	}
	return out.Bytes()
}

// enableUtility9Experimental registers the experimental Utility 9 answer (-utility9-experimental).
// Without it, Utility 9 falls through to the catch-all and gets the empty-list stub, as in v0.14.
// Must be called before the server starts.
func enableUtility9Experimental() {
	rawHandlers[methodKey{110, 9}] = func(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
		return utility9Body(nex.NewByteStreamOut(ep.LibraryVersions(), ep.ByteStreamSettings())), 0
	}
}

var rawHandlers = map[methodKey]rawHandler{
	// MatchmakeExtension method 58 (Smash-only, undocumented). Smash sends a single u32
	// (seen: 7). Experiment: answer with an empty List, the most common shape for
	// "get the list of X" calls. If Smash rejects it the log will show what it does next.
	{109, 58}: func(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
		out := nex.NewByteStreamOut(ep.LibraryVersions(), ep.ByteStreamSettings())
		out.WriteUInt32LE(0) // empty list
		return out.Bytes(), 0
	},

	// Utility::GetIntegerSettings(integerSettingIndex u32) -> Map<u16, s32>
	// Smash asks for index 0 right after login. We have no settings to give: empty map.
	{110, 7}: func(ep *nex.PRUDPEndPoint, packet nex.PacketInterface, params []byte) ([]byte, uint32) {
		out := nex.NewByteStreamOut(ep.LibraryVersions(), ep.ByteStreamSettings())
		out.WriteUInt32LE(0) // map length
		return out.Bytes(), 0
	},
}

var type8Logged sync.Once

func handleType8(pep *nex.PRUDPEndPoint, packet nex.PRUDPPacketInterface) {
	type8Logged.Do(func() {
		logf("INFO", "Smash envía paquetes PRUDP tipo 8 (flags=0x%x, %d bytes de datos); se confirman si lo piden", packet.Flags(), len(packet.Payload()))
	})
	if packet.HasFlag(constants.PacketFlagNeedsAck) {
		pep.AcknowledgePacket(packet)
	}
}

// handleOtherHTTPS answers non-WebSocket HTTPS requests that reach port 443 because the
// emulator redirects every Nintendo host here (e.g. the Nintendo Switch Online app API).
func handleOtherHTTPS(w http.ResponseWriter, r *http.Request) {
	// Nintendo account services a real console needs before it can play (consoleauth.go).
	if handleConsoleServices(w, r) {
		return
	}
	params, _ := requestParams(r)
	logf("HTTPS", "Petición a otro servicio: %s %s%s → 404  %s", r.Method, r.Host, r.URL.Path, shortBody(params))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(`{"status":404,"errorMessage":"Not available on SmashNet"}`))
}

// attachCatchAll logs every RMC request and answers the ones nobody handles.
func attachCatchAll(ep *nex.PRUDPEndPoint, tag string) {
	ep.OnData(func(packet nex.PacketInterface) {
		msg := packet.RMCMessage()
		if !msg.IsRequest {
			return
		}
		name := protocolName(msg.ProtocolID)
		if handledProtocols[msg.ProtocolID] {
			logf(tag, "→ %s (%d) método %d  [PID %s]", name, msg.ProtocolID, msg.MethodID, senderPID(packet))
			return
		}
		if h, ok := rawHandlers[methodKey{msg.ProtocolID, msg.MethodID}]; ok {
			if msg.ProtocolID == 110 && msg.MethodID == 9 {
				logf("UTIL9", "PID %s entrada=%d bytes respuesta=estructura v0 (experimental)", senderPID(packet), len(msg.Parameters))
			} else {
				logf(tag, "→ %s (%d) método %d  [PID %s] (parámetros: %s)", name, msg.ProtocolID, msg.MethodID, senderPID(packet), hexPreview(msg.Parameters, 64))
			}
			body, code := h(ep, packet, msg.Parameters)
			var resp *nex.RMCMessage
			if code != 0 {
				resp = nex.NewRMCError(ep, code)
			} else {
				resp = nex.NewRMCSuccess(ep, body)
			}
			resp.ProtocolID = msg.ProtocolID
			resp.MethodID = msg.MethodID
			resp.CallID = msg.CallID
			nex_globals.Respond(packet, resp)
			return
		}
		// SSBU calls many DataStore (115) and Utility (110) getters during the online bring-up
		// and soft-locks / reports "unstable network connection" if they come back
		// NotImplemented. So, for those two protocols, answer every unhandled method with a
		// minimal valid response — an empty list (count = 0) with SUCCESS — which lets the game
		// proceed. DataStore method 8 is the one exception: it expects NotFound.
		if msg.ProtocolID == protoDataStore || msg.ProtocolID == protoUtility {
			if msg.ProtocolID == protoDataStore && msg.MethodID == 8 {
				logf("STUB", "%s (%d) método %d → DataStore::NotFound [PID %s]", name, msg.ProtocolID, msg.MethodID, senderPID(packet))
				resp := nex.NewRMCError(ep, nex.ResultCodes.DataStore.NotFound)
				resp.ProtocolID = msg.ProtocolID
				resp.MethodID = msg.MethodID
				resp.CallID = msg.CallID
				nex_globals.Respond(packet, resp)
				return
			}
			out := streamOut(ep)
			types.NewUInt32(0).WriteTo(out) // empty list / count = 0
			logf("STUB", "%s (%d) método %d → lista vacía (stub) [PID %s]", name, msg.ProtocolID, msg.MethodID, senderPID(packet))
			resp := nex.NewRMCSuccess(ep, out.Bytes())
			resp.ProtocolID = msg.ProtocolID
			resp.MethodID = msg.MethodID
			resp.CallID = msg.CallID
			nex_globals.Respond(packet, resp)
			return
		}

		errCode, errName := defaultErrorFor(msg.ProtocolID)
		logf("FALTA", "%s pidió %s (%d) método %d — NO IMPLEMENTADO, respondo %s [PID %s]\n         parámetros (%d bytes): %s",
			tag, name, msg.ProtocolID, msg.MethodID, errName, senderPID(packet), len(msg.Parameters), hexPreview(msg.Parameters, 256))
		resp := nex.NewRMCError(ep, errCode)
		resp.ProtocolID = msg.ProtocolID
		resp.MethodID = msg.MethodID
		resp.CallID = msg.CallID
		nex_globals.Respond(packet, resp)
	})
}

const (
	protoDataStore = 115
	protoUtility   = 110
)

// defaultErrorFor picks the error returned for unimplemented methods. For DataStore,
// "not found" (no content for you) is something games are built to handle gracefully,
// unlike "not implemented", which Smash treats as fatal for some content lookups.
func defaultErrorFor(protocolID uint16) (uint32, string) {
	switch protocolID {
	case 115: // DataStore
		return nex.ResultCodes.DataStore.NotFound, "DataStore::NotFound"
	}
	return nex.ResultCodes.Core.NotImplemented, "Core::NotImplemented"
}

// ---------------------------------------------------------------- authentication

// NEX 4.4.0+ (Switch): ValidateAndRequestTicketWithParam
func validateAndRequestTicketWithParam(err error, packet nex.PacketInterface, callID uint32, param ticket_granting_types.ValidateAndRequestTicketParam) (*nex.RMCMessage, *nex.Error) {
	if err != nil {
		logf("AUTH", "Petición de login ilegible: %v", err)
		return nil, nex.NewError(nex.ResultCodes.Core.InvalidArgument, err.Error())
	}
	logf("AUTH", "Login (WithParam): usuario=%s plataforma=%d versión NEX del juego=%d versión cliente=%d",
		maskPID(string(param.Username)), param.PlatformType, param.APIVersionGeneral, param.APIVersionCustom)
	noteGameNEXVersion(uint32(param.APIVersionGeneral))

	pid, ticket, sourceKey, nerr := loginPlayer(string(param.Username), param.ExtraData)
	if nerr != nil {
		return nil, nerr
	}

	result := ticket_granting_types.NewValidateAndRequestTicketResult()
	result.SourcePID = types.NewPID(pid)
	result.BufResponse = types.NewBuffer(ticket)
	result.ServiceNodeURL = types.NewStationURL(types.NewString(secureStationURL()))
	result.CurrentUTCTime = types.NewDateTime(0).Now()
	result.ReturnMsg = types.NewString(buildName())
	result.SourceKey = types.NewString(hex.EncodeToString(sourceKey))

	out := nex.NewByteStreamOut(authEndpoint.LibraryVersions(), authEndpoint.ByteStreamSettings())
	result.WriteTo(out)

	resp := nex.NewRMCSuccess(authEndpoint, out.Bytes())
	resp.ProtocolID = ticket_granting.ProtocolID
	resp.MethodID = ticket_granting.MethodLoginWithContext
	resp.CallID = callID
	return resp, nil
}

// Before NEX 4.4.0 (Switch): ValidateAndRequestTicketWithCustomData (LoginEx)
func validateAndRequestTicketWithCustomData(err error, packet nex.PacketInterface, callID uint32, strUserName types.String, oExtraData types.DataHolder) (*nex.RMCMessage, *nex.Error) {
	if err != nil {
		logf("AUTH", "Petición de login ilegible: %v", err)
		return nil, nex.NewError(nex.ResultCodes.Core.InvalidArgument, err.Error())
	}
	logf("AUTH", "Login (CustomData): usuario=%s", maskPID(string(strUserName)))

	pid, ticket, sourceKey, nerr := loginPlayer(string(strUserName), oExtraData)
	if nerr != nil {
		return nil, nerr
	}

	connData := types.NewRVConnectionData()
	connData.StationURL = types.NewStationURL(types.NewString(secureStationURL()))
	connData.SpecialProtocols = types.NewList[types.UInt8]()
	connData.StationURLSpecialProtocols = types.NewStationURL("")
	connData.Time = types.NewDateTime(0).Now()

	out := nex.NewByteStreamOut(authEndpoint.LibraryVersions(), authEndpoint.ByteStreamSettings())
	types.NewQResultSuccess(nex.ResultCodes.Core.Unknown).WriteTo(out)
	types.NewPID(pid).WriteTo(out)
	types.NewBuffer(ticket).WriteTo(out)
	connData.WriteTo(out)
	types.NewString(buildName()).WriteTo(out)
	types.NewString(hex.EncodeToString(sourceKey)).WriteTo(out)

	resp := nex.NewRMCSuccess(authEndpoint, out.Bytes())
	resp.ProtocolID = ticket_granting.ProtocolID
	resp.MethodID = ticket_granting.MethodLoginEx
	resp.CallID = callID
	return resp, nil
}

// RequestTicket is only used if the first ticket wasn't for the secure server. Ours always
// is, so a Switch client should never need it; answer with an error and log it.
func requestTicket(err error, packet nex.PacketInterface, callID uint32, idSource types.PID, idTarget types.PID) (*nex.RMCMessage, *nex.Error) {
	logf("AUTH", "RequestTicket inesperado (origen %s → destino %d)", pidString(uint64(idSource)), uint64(idTarget))
	return nil, nex.NewError(nex.ResultCodes.Core.NotImplemented, "RequestTicket not supported")
}

// loginPlayer validates the username/PID, creates the account if needed and builds a ticket
// for the secure server, encrypted with a fresh random source key.
func loginPlayer(username string, extra types.DataHolder) (uint64, []byte, []byte, *nex.Error) {
	pid, ok := parsePID(username)
	if !ok {
		logf("AUTH", "Rechazado: el usuario %q no es un PID", username)
		return 0, nil, nil, nex.NewError(nex.ResultCodes.RendezVous.InvalidUsername, "bad username")
	}
	if pid == pidRejected {
		logf("AUTH", "Rechazado: el emulador envió el PID 0xcafe → no hay PID configurado o la versión de Smash no es la correcta (13.0.5)")
		return 0, nil, nil, nex.NewError(nex.ResultCodes.RendezVous.InvalidUsername, "no PID / wrong game version")
	}
	if pid <= pidSecureServer {
		return 0, nil, nil, nex.NewError(nex.ResultCodes.RendezVous.InvalidUsername, "reserved PID")
	}

	if extra.Object != nil {
		if info, ok := extra.Object.(ticket_granting_types.AuthenticationInfo); ok {
			logf("AUTH", "  token recibido (%d caracteres, tipo %d, NGS %d, server %d)",
				len(string(info.Token)), info.TokenType, info.NGSVersion, info.ServerVersion)
		}
	}

	account, isNew := touchAccount(pid)
	if isNew {
		logf("AUTH", "  ¡Jugador nuevo! Cuenta creada automáticamente (%s)", maskPID(username))
	} else {
		logf("AUTH", "  Jugador conocido (%s), login nº %d", maskPID(username), account.Logins)
	}

	source := nex.NewAccount(types.NewPID(pid), username, "", true)
	sourceKey := make([]byte, 16)
	if _, err := rand.Read(sourceKey); err != nil {
		return 0, nil, nil, nex.NewError(nex.ResultCodes.Authentication.Unknown, "rng")
	}
	ticket, nerr := generateTicket(source, secureServerAccount, sourceKey)
	if nerr != nil {
		logf("AUTH", "  Error generando el ticket: %s", nerr.Error())
		return 0, nil, nil, nerr
	}
	return pid, ticket, sourceKey, nil
}

// generateTicket is adapted from nex-protocols-common-go's ticket-granting/generate_ticket.go (AGPL-3.0).
func generateTicket(source, target *nex.Account, sourceKey []byte) ([]byte, *nex.Error) {
	targetKey := nex.DeriveKerberosKey(target.PID, []byte(target.Password))
	sessionKey := make([]byte, nexServer.SessionKeyLength)
	if _, err := rand.Read(sessionKey); err != nil {
		return nil, nex.NewError(nex.ResultCodes.Authentication.Unknown, "rng")
	}

	internal := nex.NewKerberosTicketInternalData(nexServer)
	internal.Issued = types.NewDateTime(0).Now()
	internal.SourcePID = source.PID
	internal.SessionKey = sessionKey

	encInternal, err := internal.Encrypt(targetKey, nex.NewByteStreamOut(authEndpoint.LibraryVersions(), authEndpoint.ByteStreamSettings()))
	if err != nil {
		return nil, nex.NewError(nex.ResultCodes.Authentication.Unknown, "encrypt internal")
	}

	ticket := nex.NewKerberosTicket()
	ticket.SessionKey = sessionKey
	ticket.TargetPID = target.PID
	ticket.InternalData = types.NewBuffer(encInternal)

	enc, err := ticket.Encrypt(sourceKey, nex.NewByteStreamOut(authEndpoint.LibraryVersions(), authEndpoint.ByteStreamSettings()))
	if err != nil {
		return nil, nex.NewError(nex.ResultCodes.Authentication.Unknown, "encrypt ticket")
	}
	return enc, nil
}

// ---------------------------------------------------------------- helpers

var announcedGameVersion uint32

func noteGameNEXVersion(v uint32) {
	if v == 0 || v == announcedGameVersion {
		return
	}
	announcedGameVersion = v
	major, minor, patch := v/10000, (v/100)%100, v%100
	logf("INFO", "El juego usa NEX %d.%d.%d (el servidor anuncia %s). Si las salas fallan, prueba -nex-version %d.%d.%d",
		major, minor, patch, cfg.NEXVersion, major, minor, patch)
}

func buildName() string { return "SmashNet" }

func parseLibraryVersion(s string) *nex.LibraryVersion {
	parts := strings.Split(s, ".")
	n := [3]int{}
	for i := 0; i < 3 && i < len(parts); i++ {
		n[i], _ = strconv.Atoi(parts[i])
	}
	return nex.NewLibraryVersion(n[0], n[1], n[2])
}

func parsePID(s string) (uint64, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return v, err == nil && v != 0
}

func pidString(pid uint64) string { return maskPID(strconv.FormatUint(pid, 10)) }

// maskPID hides most of the PID in logs: on this network a PID works like a password.
func maskPID(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return "…" + s[len(s)-4:]
}

func senderPID(packet nex.PacketInterface) string {
	if c, ok := packet.Sender().(*nex.PRUDPConnection); ok {
		return pidString(uint64(c.PID()))
	}
	return "?"
}

func hexPreview(b []byte, max int) string {
	if len(b) > max {
		return hex.EncodeToString(b[:max]) + "…"
	}
	return hex.EncodeToString(b)
}
