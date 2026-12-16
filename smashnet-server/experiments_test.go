package main

// Tests for the lab experiments. The key property: with every switch off, the server behaves
// like v0.14 (no search filter, Utility 9 → catch-all stub, NAT replies unchanged).

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/PretendoNetwork/nex-go/v2"
	"github.com/PretendoNetwork/nex-go/v2/types"
	mm "github.com/PretendoNetwork/nex-protocols-go/v2/match-making/types"
)

// Search attributes as Smash really sends them (taken from a production log, method 52).
func smashLikeCriteria() mm.MatchmakeSessionSearchCriteria {
	c := mm.NewMatchmakeSessionSearchCriteria()
	c.Attribs = types.List[types.String]{"0", "", "", "1", "1", "7"}
	return c
}

func TestStrictSearchOffKeepsV014(t *testing.T) {
	lab(t) // isolated arenas map (from qplay_test.go)
	qEnabled = false
	old := strictSearch
	t.Cleanup(func() { strictSearch = old })

	a := sample(1) // session with no attributes, so the strict filter would drop it
	arenas[1] = a

	strictSearch = false
	if got := browseArenas(2, smashLikeCriteria(), 0, 10); len(got) != 1 {
		t.Fatalf("strict-search apagado debe ignorar atributos como v0.14: %d resultados", len(got))
	}
	strictSearch = true
	if got := browseArenas(2, smashLikeCriteria(), 0, 10); len(got) != 0 {
		t.Fatalf("strict-search encendido debería filtrar: %d resultados", len(got))
	}
}

func TestFilters(t *testing.T) {
	s := mm.NewMatchmakeSession()
	s.GameMode = 7
	s.Attributes = types.List[types.UInt32]{0, 9, 3, 4, 1, 1}
	c := mm.NewMatchmakeSessionSearchCriteria()
	c.GameMode = "7"
	c.Attribs = types.List[types.String]{"0", "", "3", "", "1", "1"}
	if !matchesSearch(s, c) {
		t.Fatal("valid")
	}
	s.GameMode = 1
	if matchesSearch(s, c) {
		t.Fatal("mode")
	}
	s.GameMode = 7
	s.Attributes[2] = 2
	if matchesSearch(s, c) {
		t.Fatal("attribute")
	}
	c.Attribs[2] = ""
	if !matchesSearch(s, c) {
		t.Fatal("wildcard")
	}
}

func TestUtility9DefaultIsStub(t *testing.T) {
	key := methodKey{110, 9}
	if rawHandlers[key] != nil {
		t.Fatal("sin -utility9-experimental, Utility 9 no debe tener manejador propio (va al stub como v0.14)")
	}
	enableUtility9Experimental()
	t.Cleanup(func() { delete(rawHandlers, key) })
	if rawHandlers[key] == nil {
		t.Fatal("el interruptor no registró el manejador")
	}

	lv := nex.NewLibraryVersions()
	st := nex.NewByteStreamSettings()
	st.UseStructureHeader = true
	data := utility9Body(nex.NewByteStreamOut(lv, st))
	in := nex.NewByteStreamIn(data, lv, st)
	var header types.Structure
	if header.ExtractHeaderFrom(in) != nil || in.Remaining() != 12 {
		t.Fatal(data)
	}
}

// NAT replies must be exactly as in v0.14: everything from the socket it arrived on, except
// type 2 (other IP). And a closed socket must end the loop instead of spinning.
func TestNATProbesV014(t *testing.T) {
	ip := net.IPv4(127, 0, 0, 1).To4()
	sock := func() *net.UDPConn {
		c, err := listenNAT(ip, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	client, otherPort, otherIP, in := sock(), sock(), sock(), sock()
	done := make(chan struct{})
	go func() { new(natSockets).serve(natEndpoint{in, ip, otherPort, otherIP}); close(done) }()

	for _, id := range []uint32{1, 2, 3, 4, 5, 101, 102, 103} {
		b := make([]byte, 16)
		binary.BigEndian.PutUint32(b, id)
		if _, err := client.WriteToUDP(b, in.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
		client.SetReadDeadline(time.Now().Add(time.Second))
		n, from, err := client.ReadFromUDP(b)
		want := in
		if id == 2 {
			want = otherIP
		}
		if err != nil || n != 16 || from.String() != want.LocalAddr().String() || binary.BigEndian.Uint32(b) != id ||
			int(binary.BigEndian.Uint32(b[4:])) != client.LocalAddr().(*net.UDPAddr).Port {
			t.Fatalf("tipo %d: respondió desde %v (esperado %v), err=%v", id, from, want.LocalAddr(), err)
		}
	}

	in.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("con el socket cerrado, el bucle del NAT debería terminar")
	}
}
