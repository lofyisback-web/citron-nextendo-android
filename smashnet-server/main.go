// SmashNet — servidor online alternativo para Super Smash Bros. Ultimate (Citron/Nextendo fork).
//
// # Copyright (C) 2026 SmashNet contributors
//
// This program is free software: you can redistribute it and/or modify it under the terms of
// the GNU Affero General Public License as published by the Free Software Foundation, either
// version 3 of the License, or (at your option) any later version. It builds on
// PretendoNetwork's nex-go, nex-protocols-go and (vendored) nex-protocols-common-go, which are
// AGPL-3.0 as well. If you run a modified version for other people, you must offer them its
// source code.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// Super Smash Bros. Ultimate (Switch). Source: kinnay/NintendoClients wiki, "Game Server List".
const (
	SmashGameServerID = 0x23380901
	SmashAccessKey    = "9587602b"
)

type Config struct {
	PublicIP    string // IP that clients can reach (used in NAT check replies)
	SecondaryIP string // optional second public IP for NAT filtering tests (type 2)
	NEXPort     int    // WebSocket (TLS) port for NEX — must be 443 for the game
	NEXVersion  string // NEX library version, e.g. "4.0.0"
	DataDir     string // where accounts, certificates and logs live
	NoNATCheck  bool
	VerboseRMC  bool
}

var cfg Config

func main() {
	flag.StringVar(&cfg.PublicIP, "public-ip", "", "IP pública del servidor (por defecto se detecta la IP local)")
	flag.StringVar(&cfg.SecondaryIP, "secondary-ip", "", "segunda IP pública opcional para la prueba de NAT")
	flag.IntVar(&cfg.NEXPort, "nex-port", 443, "puerto HTTPS/WebSocket de NEX (el juego usa 443)")
	flag.StringVar(&cfg.NEXVersion, "nex-version", "4.0.0", "versión de la librería NEX que se anuncia")
	flag.StringVar(&cfg.DataDir, "data", "smashnet-data", "carpeta de datos (cuentas, certificados, logs)")
	flag.BoolVar(&cfg.NoNATCheck, "no-natcheck", false, "no arrancar el servidor de prueba de NAT")
	flag.BoolVar(&cfg.VerboseRMC, "verbose", false, "registrar el contenido completo de cada llamada")
	flag.StringVar(&answer55Mode, "prueba-id", "", "prueba: formato de la respuesta al método 55 de Smash (texto, u32, u64, struct-solo, no)")
	// Experimentos: cada uno con su propio interruptor y todos apagados por defecto, para que
	// sin opciones el servidor se comporte exactamente como la v0.14.
	flag.BoolVar(&qEnabled, "qplay-lab", false, "experimento: emparejamiento 1v1 con los IDs especiales QMAKE/QPLAY")
	flag.BoolVar(&strictSearch, "strict-search", false, "experimento: filtrar las búsquedas de arenas por modo y atributos")
	utility9 := flag.Bool("utility9-experimental", false, "experimento: responder Utility 9 con una estructura de tres ceros")
	flag.Parse()
	if *utility9 {
		enableUtility9Experimental()
	}

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fmt.Println("No se pudo crear la carpeta de datos:", err)
		os.Exit(1)
	}
	initLog(cfg.DataDir)

	if cfg.PublicIP == "" {
		cfg.PublicIP = detectLocalIP()
	}
	if net.ParseIP(cfg.PublicIP).To4() == nil {
		logf("ERROR", "La IP pública %q no es una IPv4 válida", cfg.PublicIP)
		os.Exit(1)
	}

	logf("INFO", "===== SmashNet — Super Smash Bros. Ultimate =====")
	logf("INFO", "IP pública: %s   puerto NEX: %d   versión NEX: %s", cfg.PublicIP, cfg.NEXPort, cfg.NEXVersion)
	logf("INFO", "Servidor de juego: g%08x-lp1.s.n.srv.nintendo.net", SmashGameServerID)
	logf("INFO", "Experimentos: qplay-lab=%v strict-search=%v utility9-experimental=%v", qEnabled, strictSearch, *utility9)

	// Only one server can use the game's port at a time: fail with a clear message instead
	// of a crash when another copy (or another program) already has it.
	if l, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.NEXPort)); err != nil {
		logf("ERROR", "El puerto %d ya está en uso. ¿Hay otro servidor SmashNet abierto? Ciérralo y vuelve a intentarlo.", cfg.NEXPort)
		logf("ERROR", "(detalle: %v)", err)
		os.Exit(1)
	} else {
		l.Close()
	}

	if err := loadAccounts(cfg.DataDir); err != nil {
		logf("ERROR", "No se pudieron cargar las cuentas: %v", err)
		os.Exit(1)
	}

	certFile, keyFile, err := ensureCertificate(cfg.DataDir)
	if err != nil {
		logf("ERROR", "Certificado TLS: %v", err)
		os.Exit(1)
	}

	if !cfg.NoNATCheck {
		startNATCheck(cfg.PublicIP, cfg.SecondaryIP)
	}

	startConnTest(80)
	go startNEX(certFile, keyFile)

	logf("INFO", "Listo. Esperando jugadores. Ctrl+C para cerrar.")

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	logf("INFO", "Cerrando…")
	saveAccounts()
}

func detectLocalIP() string {
	c, err := net.Dial("udp", "1.1.1.1:80")
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	return strings.Split(c.LocalAddr().String(), ":")[0]
}
