package main

import (
	"encoding/binary"
	"errors"
	"net"
	"time"
)

// NAT check server (nncs1/nncs2-lp1.n.n.srv.nintendo.net), UDP ports 10025 (primary) and
// 10125 (secondary). Protocol: 16-byte big-endian messages
//   [type][external port][external ip][server/local ip]
// Reference: kinnay/NintendoClients wiki, "NAT Check Server".
//
// The Switch (Pia) only ever sends test ids 101/102/103 and classifies its NAT by comparing
// the external port it learns across tests — so every probe must be answered FROM THE SAME
// IP AND PORT it was sent to, or the reply is filtered / the learned port is wrong and the
// console computes a garbage NAT type (and Quickplay refuses with "unstable network"). This
// matches the verified-working nncs responder (checked against the MK8 disassembly). Battle
// Arenas don't gate on NAT type, which is why the old cross-port reply never broke them.
//   type 1, 3, 4, 5, 101, 102, 103 → reply from the same IP and port it was sent to
//   type 2                         → reply from a different IP and port (needs -secondary-ip;
//                                    the Switch doesn't send it, kept for completeness)

const (
	natPrimaryPort   = 10025
	natSecondaryPort = 10125
)

type natSockets struct {
	primaryIP net.IP
}

// natEndpoint is one listening socket plus the sockets it may answer from.
type natEndpoint struct {
	conn      *net.UDPConn
	localIP   net.IP       // address written into replies (the one the client sent to)
	otherPort *net.UDPConn // same IP, other port (types 3, 102)
	otherIP   *net.UDPConn // other IP, other port (type 2); nil without a secondary IP
}

func listenNAT(ip net.IP, port int) (*net.UDPConn, error) {
	return net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: port})
}

func startNATCheck(publicIP, secondaryIP string) {
	ns := &natSockets{primaryIP: net.ParseIP(publicIP).To4()}

	if secondaryIP != "" {
		// Two IPs (the real setup, e.g. on a VPS): every socket is bound to its own address so
		// each reply leaves from exactly the IP the game sent to. Smash sends type 103 to the
		// second server (nncs2) and rejects an answer that comes back from the first IP.
		pip, sip := ns.primaryIP, net.ParseIP(secondaryIP).To4()
		var socks [4]*net.UDPConn
		addrs := []struct {
			ip   net.IP
			port int
		}{{pip, natPrimaryPort}, {pip, natSecondaryPort}, {sip, natPrimaryPort}, {sip, natSecondaryPort}}
		ok := true
		for i, a := range addrs {
			c, err := listenNAT(a.ip, a.port)
			if err != nil {
				logf("ERROR", "Prueba de NAT: no se pudo abrir %s:%d: %v", a.ip, a.port, err)
				logf("ERROR", "¿Está la IP %s configurada en este servidor? (ver la guía del VPS)", a.ip)
				ok = false
				break
			}
			socks[i] = c
		}
		if ok {
			eps := []natEndpoint{
				{socks[0], pip, socks[1], socks[3]},
				{socks[1], pip, socks[0], socks[2]},
				{socks[2], sip, socks[3], socks[1]},
				{socks[3], sip, socks[2], socks[0]},
			}
			for _, ep := range eps {
				go ns.serve(ep)
			}
			logf("INFO", "Prueba de NAT en UDP %d y %d en %s y %s", natPrimaryPort, natSecondaryPort, pip, sip)
			return
		}
		for _, c := range socks {
			if c != nil {
				c.Close()
			}
		}
		logf("AVISO", "Sigo con la prueba de NAT en todas las direcciones (puede fallar con dos IPs)")
	}

	// One IP (local tests): listen on all interfaces; replies use the system's choice of address.
	p1, err := listenNAT(nil, natPrimaryPort)
	if err != nil {
		logf("ERROR", "Prueba de NAT: no se pudo abrir UDP %d: %v", natPrimaryPort, err)
		return
	}
	p2, err := listenNAT(nil, natSecondaryPort)
	if err != nil {
		logf("ERROR", "Prueba de NAT: no se pudo abrir UDP %d: %v", natSecondaryPort, err)
		return
	}
	go ns.serve(natEndpoint{p1, ns.primaryIP, p2, nil})
	go ns.serve(natEndpoint{p2, ns.primaryIP, p1, nil})
	logf("INFO", "Prueba de NAT en UDP %d y %d (sin IP secundaria)", natPrimaryPort, natSecondaryPort)
}

func (ns *natSockets) serve(ep natEndpoint) {
	conn := ep.conn
	buf := make([]byte, 64)
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return // socket closed on purpose (shutdown / tests)
			}
			// Transient error: log it and keep serving. The short pause avoids a busy loop if the
			// error repeats; NAT probes are cheap to retry for the game.
			logf("NAT", "Error al leer en %s: %v (sigo escuchando)", conn.LocalAddr(), err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if n != 16 {
			logf("NAT", "Mensaje de %d bytes (se esperaban 16) desde %s, ignorado", n, maskIP(addr.IP))
			continue
		}
		msgType := binary.BigEndian.Uint32(buf[0:4])
		ip4 := addr.IP.To4()
		if ip4 == nil {
			continue
		}

		reply := make([]byte, 16)
		binary.BigEndian.PutUint32(reply[0:4], msgType)
		binary.BigEndian.PutUint32(reply[4:8], uint32(addr.Port))
		copy(reply[8:12], ip4)
		if ep.localIP != nil {
			copy(reply[12:16], ep.localIP)
		}

		var out *net.UDPConn
		switch msgType {
		case 1, 3, 4, 5, 101, 102, 103:
			out = conn // same IP and port the client sent to (what Pia expects)
		case 2:
			out = ep.otherIP // nil without a secondary IP → no reply
		default:
			logf("NAT", "Tipo de mensaje desconocido %d desde %s", msgType, maskIP(ip4))
			continue
		}
		local := conn.LocalAddr().(*net.UDPAddr)
		if out == nil {
			logf("NAT", "Tipo %d recibido en el puerto %d desde %s: sin respuesta (necesita IP secundaria)", msgType, local.Port, maskIP(ip4))
			continue
		}
		if _, err := out.WriteToUDP(reply, addr); err != nil {
			logf("NAT", "Error al responder tipo %d desde %s a %s: %v", msgType, out.LocalAddr(), maskIP(ip4), err)
			continue
		}
		logf("NAT", "Tipo %d recibido en %s desde %s → respondido desde %s", msgType, local, maskIP(ip4), out.LocalAddr())
	}
}

// maskIP hides the last two octets of a player's IP in the logs.
func maskIP(ip net.IP) string {
	ip4 := ip.To4()
	if ip4 == nil {
		return "?"
	}
	return net.IPv4(ip4[0], ip4[1], 0, 0).String()[:len(net.IPv4(ip4[0], ip4[1], 0, 0).String())-3] + "x.x"
}
