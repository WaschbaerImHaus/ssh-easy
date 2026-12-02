// Paket main - Tests: freier Platz im Datei-Manager (Build 93, Teil 2)
//
// Prüft die Platzanzeige aus filemanager_space.go (Nutzerwunsch 2026-11-30:
// "wie viel platz auf dem jeweiligen pfad ist wäre nett wie im originalen mc"):
//   - computeFreeSpace: Bavail statt Bfree, Frsize (bei 0 Bsize), Überlauf per
//     bits.Mul64, Blocks 0, Bavail > Blocks, MaxUint64, Prozent 0..100
//   - formatSpaceSize / fmSpace.text: Basis 1024, abgerundet, unter 10 eine
//     Nachkommastelle, nie "1024K"
//   - localSpaceFromBytes, localFS.FreeSpace (echtes Dateisystem, Windows-
//     Laufwerksliste ohne Anzeige)
//   - sftpFS.FreeSpace gegen den In-Prozess-SFTP-Server (statvfs@openssh.com
//     echt) und gegen einen Handschlag-Server OHNE die Erweiterung (dann wird
//     nichts gesendet) bzw. mit Fehlerantwort (dann ist die Anzeige für die
//     Verbindung aus und es wird nicht erneut gefragt)
//
// @author Kurt Ingwer
// @date   2026-12-02 13:12
package main

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// --- computeFreeSpace ---

// TestComputeFreeSpaceBasic - Normalfall: Blockgröße Frsize, Bavail frei,
// Prozent aus den Blockzahlen (nicht aus den Bytes gerundet).
func TestComputeFreeSpaceBasic(t *testing.T) {
	got, ok := computeFreeSpace(50, 100, 4096, 512)
	if !ok || got.free != 50*4096 || got.total != 100*4096 || got.percent != 50 {
		t.Errorf("computeFreeSpace = %+v, %v", got, ok)
	}
	// Prozent wird abgerundet: 1 von 3 Blöcken = 33 %
	if got, ok := computeFreeSpace(1, 3, 1, 1); !ok || got.percent != 33 {
		t.Errorf("1/3: %+v, %v; erwartet 33 %%", got, ok)
	}
	// Ganz voll: 0 Byte frei ist eine gültige Anzeige
	if got, ok := computeFreeSpace(0, 100, 4096, 0); !ok || got.free != 0 || got.percent != 0 {
		t.Errorf("voll: %+v, %v", got, ok)
	}
	// Ganz leer: 100 %
	if got, ok := computeFreeSpace(100, 100, 4096, 0); !ok || got.percent != 100 {
		t.Errorf("leer: %+v, %v", got, ok)
	}
}

// TestComputeFreeSpaceUnitFallback - Blockgröße: Frsize, bei 0 Bsize, sind
// beide 0 gibt es keine Anzeige (sonst 0 Byte gesamt).
func TestComputeFreeSpaceUnitFallback(t *testing.T) {
	if got, ok := computeFreeSpace(10, 20, 0, 1024); !ok || got.free != 10*1024 {
		t.Errorf("Frsize 0 -> Bsize: %+v, %v", got, ok)
	}
	if got, ok := computeFreeSpace(10, 20, 2048, 1024); !ok || got.free != 10*2048 {
		t.Errorf("Frsize hat Vorrang: %+v, %v", got, ok)
	}
	if _, ok := computeFreeSpace(10, 20, 0, 0); ok {
		t.Error("Frsize 0 und Bsize 0: Anzeige trotz fehlender Blockgröße")
	}
}

// TestComputeFreeSpaceImplausible - der Server ist nicht vertrauenswürdig:
// Blocks 0 und Bavail > Blocks ergeben keine Anzeige (kein "200 %", keine
// Division durch 0).
func TestComputeFreeSpaceImplausible(t *testing.T) {
	cases := []struct {
		label                      string
		bavail, blocks, frsize, bs uint64
	}{
		{"Blocks 0", 0, 0, 4096, 4096},
		{"Blocks 0, Bavail > 0", 5, 0, 4096, 4096},
		{"Bavail > Blocks", 101, 100, 4096, 4096},
		{"Bavail MaxUint64, Blocks klein", math.MaxUint64, 1, 4096, 4096},
	}
	for _, c := range cases {
		if got, ok := computeFreeSpace(c.bavail, c.blocks, c.frsize, c.bs); ok {
			t.Errorf("%s: Anzeige %+v", c.label, got)
		}
	}
}

// TestComputeFreeSpaceOverflow - Überlauf der Multiplikation (Blocks x
// Blockgröße > 2^64): keine Anzeige statt eines kleinen, falschen Werts.
// Gegenprobe knapp unterhalb der Grenze: gültig.
func TestComputeFreeSpaceOverflow(t *testing.T) {
	if _, ok := computeFreeSpace(math.MaxUint64, math.MaxUint64, 4096, 0); ok {
		t.Error("MaxUint64 Blöcke x 4096: Anzeige trotz Überlauf")
	}
	if _, ok := computeFreeSpace(1, 1<<60, 16, 0); ok {
		t.Error("2^60 x 16 = 2^64: Anzeige trotz Überlauf (total)")
	}
	// Nur der frei-Wert läuft über? Unmöglich (bavail <= blocks), aber total
	// trägt dann ebenfalls: geprüft über den Rand
	got, ok := computeFreeSpace(1<<60, 1<<60, 15, 0)
	if !ok || got.total != 15<<60 || got.free != 15<<60 || got.percent != 100 {
		t.Errorf("knapp unter der Grenze: %+v, %v", got, ok)
	}
	// Frsize MaxUint64, ein Block
	got, ok = computeFreeSpace(1, 1, math.MaxUint64, 0)
	if !ok || got.total != math.MaxUint64 || got.percent != 100 {
		t.Errorf("1 Block x MaxUint64: %+v, %v", got, ok)
	}
	if _, ok = computeFreeSpace(1, 2, math.MaxUint64, 0); ok {
		t.Error("2 Blöcke x MaxUint64: Anzeige trotz Überlauf")
	}
	// Größer als MaxInt64, aber kein Überlauf: keine Panik, Anzeige möglich
	got, ok = computeFreeSpace(math.MaxUint64, math.MaxUint64, 1, 0)
	if !ok || got.percent != 100 || got.free != math.MaxUint64 {
		t.Errorf("MaxUint64 Blöcke x 1: %+v, %v", got, ok)
	}
	_ = got.text()
}

// TestComputeFreeSpacePercentRange - Eigenschaftstest: für viele Werte
// (feste Folge) liegt der Prozentwert immer in 0..100, frei <= gesamt.
func TestComputeFreeSpacePercentRange(t *testing.T) {
	state := uint64(88172645463325252)
	next := func() uint64 {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		return state
	}
	shown := 0
	for i := 0; i < 20000; i++ {
		blocks, bavail := next()>>uint(next()%64), next()>>uint(next()%64)
		unit := next() >> uint(next()%64)
		got, ok := computeFreeSpace(bavail, blocks, unit, 0)
		if !ok {
			continue
		}
		shown++
		if got.percent < 0 || got.percent > 100 || got.free > got.total {
			t.Fatalf("(%d, %d, %d): %+v", bavail, blocks, unit, got)
		}
	}
	if shown < 100 {
		t.Errorf("nur %d Anzeigen in 20000 Fällen - Eigenschaftstest zu schwach", shown)
	}
}

// TestComputeFreeSpaceHighPercentNoRounding - Bavail knapp unter Blocks mit
// riesigen Zahlen: 99 %, nicht 100 % (die Prozentrechnung läuft ohne
// Überlauf und ohne Gleitkomma).
func TestComputeFreeSpaceHighPercentNoRounding(t *testing.T) {
	got, ok := computeFreeSpace(math.MaxUint64-1, math.MaxUint64, 1, 0)
	if !ok || got.percent != 99 {
		t.Errorf("%+v, %v; erwartet 99 %%", got, ok)
	}
	got, ok = computeFreeSpace(1, math.MaxUint64, 1, 0)
	if !ok || got.percent != 0 {
		t.Errorf("%+v, %v; erwartet 0 %%", got, ok)
	}
}

// --- Formatierung ---

// TestFormatSpaceSize - Basis 1024, abgerundet, unter 10 eine
// Nachkommastelle, nie "1024K" oder "10.0K" durch Aufrunden.
func TestFormatSpaceSize(t *testing.T) {
	const k = 1024
	cases := []struct {
		n    uint64
		want string
	}{
		{0, "0B"},
		{1, "1B"},
		{1023, "1023B"},
		{k, "1.0K"},
		{1536, "1.5K"},
		{10*k - 1, "9.9K"},
		{10 * k, "10K"},
		{k*k - 1, "1023K"},
		{k * k, "1.0M"},
		{10*k*k - 1, "9.9M"},
		{19 * k * k * k, "19G"},
		{9*k*k*k + 3*k*k*k/10, "9.2G"},
		{k * k * k * k, "1.0T"},
		{k * k * k * k * k, "1.0P"},
		{1 << 60, "1.0E"},
		{15 << 60, "15E"},
	}
	for _, c := range cases {
		if got := formatSpaceSize(c.n); got != c.want {
			t.Errorf("formatSpaceSize(%d) = %q, erwartet %q", c.n, got, c.want)
		}
	}
}

// TestFormatSpaceSizeMaxUint64 - Fund beim Schreiben der Tests 2026-12-02
// (behoben in Build 93): formatSpaceSize rechnete in float64; MaxUint64 wurde
// zu 2^64 aufgerundet und erschien als "16E" statt abgerundet "15E". Die Regel
// "abgerundet" (nie mehr anzeigen als da ist) gilt auch am obersten Rand.
func TestFormatSpaceSizeMaxUint64(t *testing.T) {
	if got := formatSpaceSize(math.MaxUint64); got != "15E" {
		t.Errorf("formatSpaceSize(MaxUint64) = %q, erwartet \"15E\" (abgerundet)", got)
	}
}

// TestFmSpaceText - die Anzeige "frei/gesamt (Prozent%)".
func TestFmSpaceText(t *testing.T) {
	s := fmSpace{free: 5 << 30, total: 10 << 30, percent: 50}
	if got := s.text(); got != "5.0G/10G (50%)" {
		t.Errorf("text() = %q", got)
	}
	if got := (fmSpace{}).text(); got != "0B/0B (0%)" {
		t.Errorf("leer: %q", got)
	}
}

// TestFmPanelSpaceClear - clear verwirft den Wert, behält aber den
// Abfragezustand (busy/seq), damit keine zweite Abfrage parallel läuft.
func TestFmPanelSpaceClear(t *testing.T) {
	s := fmPanelSpace{value: fmSpace{free: 1}, ok: true, path: "/x", busy: true, seq: 7}
	s.clear()
	if s.ok || s.path != "" || s.value != (fmSpace{}) || !s.busy || s.seq != 7 {
		t.Errorf("clear: %+v", s)
	}
}

// --- lokal ---

// TestLocalSpaceFromBytes - Windows-Werte (Bytes) wie statvfs mit
// Blockgröße 1: frei > gesamt oder gesamt 0 = keine Anzeige.
func TestLocalSpaceFromBytes(t *testing.T) {
	if got, ok := localSpaceFromBytes(250, 1000); !ok || got.free != 250 || got.total != 1000 || got.percent != 25 {
		t.Errorf("%+v, %v", got, ok)
	}
	if _, ok := localSpaceFromBytes(10, 0); ok {
		t.Error("gesamt 0: Anzeige")
	}
	if _, ok := localSpaceFromBytes(11, 10); ok {
		t.Error("frei > gesamt: Anzeige")
	}
	if got, ok := localSpaceFromBytes(math.MaxUint64, math.MaxUint64); !ok || got.percent != 100 {
		t.Errorf("MaxUint64: %+v, %v", got, ok)
	}
}

// TestLocalFSFreeSpaceDriveList - Windows-Laufwerksliste "/": keine Anzeige
// (die Liste liegt auf keinem Laufwerk) und kein Zugriff aufs Dateisystem.
func TestLocalFSFreeSpaceDriveList(t *testing.T) {
	win := &localFS{home: "/", windows: true}
	if _, ok := win.FreeSpace("/"); ok {
		t.Error("Anzeige in der Laufwerksliste")
	}
	if _, ok := win.FreeSpace("/C:/../.."); ok {
		// "/C:/../.." räumt zu "/" auf
		t.Error("Anzeige für den bereinigten Pfad /")
	}
}

// TestFmQueryFreeSpaceUnsupported - Dateisysteme ohne spaceReporter (Fakes,
// memFS) liefern keine Anzeige und lösen keinen Zugriff aus.
func TestFmQueryFreeSpaceUnsupported(t *testing.T) {
	if _, ok := fmQueryFreeSpace(newMemFS("/h"), "/h"); ok {
		t.Error("memFS meldet Platz")
	}
	if _, ok := fmQueryFreeSpace(newFakeFS(), "/home/kurt"); ok {
		t.Error("fakeRemoteFS meldet Platz")
	}
}

// --- SFTP ---

// TestSFTPFreeSpaceNilAndEmpty - ein nil-sftpFS und ein sftpFS ohne Client
// stürzen nicht ab und liefern keine Anzeige.
func TestSFTPFreeSpaceNilAndEmpty(t *testing.T) {
	var nilFS *sftpFS
	if _, ok := nilFS.FreeSpace("/"); ok {
		t.Error("nil-sftpFS meldet Platz")
	}
	if _, ok := (&sftpFS{}).FreeSpace("/"); ok {
		t.Error("sftpFS ohne Client meldet Platz")
	}
}

// miniSFTPServer ist ein Handschlag-Server über net.Pipe: antwortet auf INIT
// mit VERSION (optional mit Erweiterungen), zählt danach jedes Paket und
// beantwortet "extended"-Anfragen (Typ 200) mit einer Fehlerantwort.
type miniSFTPServer struct {
	// Zahl der Pakete nach dem Handschlag
	packets atomic.Int32
	// Zahl der extended-Pakete (Typ 200)
	extended atomic.Int32
}

// startMiniSFTP startet den Server und liefert einen sftpFS mit Client.
func startMiniSFTP(t *testing.T, extensions []string) (*sftpFS, *miniSFTPServer) {
	t.Helper()
	cliConn, srvConn := net.Pipe()
	srv := &miniSFTPServer{}
	go func() {
		defer srvConn.Close()
		readPacket := func() (byte, []byte, error) {
			var hdr [4]byte
			if _, err := io.ReadFull(srvConn, hdr[:]); err != nil {
				return 0, nil, err
			}
			body := make([]byte, binary.BigEndian.Uint32(hdr[:]))
			if _, err := io.ReadFull(srvConn, body); err != nil {
				return 0, nil, err
			}
			return body[0], body[1:], nil
		}
		if typ, _, err := readPacket(); err != nil || typ != 1 {
			return
		}
		// VERSION 3 mit Erweiterungen (Name, Daten)
		body := []byte{2, 0, 0, 0, 3}
		for _, name := range extensions {
			body = binary.BigEndian.AppendUint32(body, uint32(len(name)))
			body = append(body, name...)
			body = binary.BigEndian.AppendUint32(body, 1)
			body = append(body, '2')
		}
		out := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
		if _, err := srvConn.Write(append(out, body...)); err != nil {
			return
		}
		for {
			typ, rest, err := readPacket()
			if err != nil {
				return
			}
			srv.packets.Add(1)
			if typ != 200 || len(rest) < 4 {
				continue
			}
			srv.extended.Add(1)
			// STATUS (101): Kennung, Code 4 (Failure), Text, Sprache
			reply := []byte{101}
			reply = append(reply, rest[:4]...)
			reply = binary.BigEndian.AppendUint32(reply, 4)
			reply = binary.BigEndian.AppendUint32(reply, 4)
			reply = append(reply, "fail"...)
			reply = binary.BigEndian.AppendUint32(reply, 0)
			frame := binary.BigEndian.AppendUint32(nil, uint32(len(reply)))
			if _, err := srvConn.Write(append(frame, reply...)); err != nil {
				return
			}
		}
	}()
	client, err := sftp.NewClientPipe(cliConn, cliConn)
	if err != nil {
		cliConn.Close()
		t.Fatalf("NewClientPipe: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = cliConn.Close() })
	return &sftpFS{Client: client}, srv
}

// TestSFTPFreeSpaceWithoutExtensionSendsNothing - Server ohne
// statvfs@openssh.com: keine Anfrage, keine Anzeige, kein Abschalten (es
// gibt nichts zu melden). Auch nach mehrfachem Fragen kein einziges Paket.
func TestSFTPFreeSpaceWithoutExtensionSendsNothing(t *testing.T) {
	fsys, srv := startMiniSFTP(t, []string{"posix-rename@openssh.com"})
	for i := 0; i < 3; i++ {
		if _, ok := fsys.FreeSpace("/"); ok {
			t.Fatal("Anzeige ohne Erweiterung")
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := srv.packets.Load(); n != 0 {
		t.Errorf("%d Pakete an den Server, erwartet 0", n)
	}
	if fsys.space.off.Load() {
		t.Error("Anzeige abgeschaltet, obwohl nie gefragt wurde")
	}
}

// TestSFTPFreeSpaceRequestErrorSwitchesOff - Erweiterung vorhanden, die
// Anfrage scheitert: keine Anzeige, für diese Verbindung aus; die nächste
// Abfrage sendet nichts mehr (genau EIN extended-Paket insgesamt).
func TestSFTPFreeSpaceRequestErrorSwitchesOff(t *testing.T) {
	fsys, srv := startMiniSFTP(t, []string{sftpStatVFSExtension})
	if _, ok := fsys.FreeSpace("/"); ok {
		t.Fatal("Anzeige trotz Fehlerantwort")
	}
	if !fsys.space.off.Load() {
		t.Error("Fehler schaltet die Anzeige nicht ab")
	}
	for i := 0; i < 3; i++ {
		fsys.FreeSpace("/")
	}
	if n := srv.extended.Load(); n != 1 {
		t.Errorf("%d extended-Pakete, erwartet genau 1", n)
	}
}
