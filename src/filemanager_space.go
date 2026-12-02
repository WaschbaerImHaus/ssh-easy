// Paket main - Datei-Manager (MC-Modus): freier Platz eines Fensters
// (Build 93)
//
// Nutzerwunsch 2026-11-30: "eine anzeige wie viel platz auf dem jeweiligen
// pfad ist wäre nett wie im originalen mc." Rechts in der untersten
// Rahmenzeile steht z. B. " 9.3G/19G (47%) " (frei/gesamt, Prozent frei).
//
// Quellen:
//   - Server: SFTP-Erweiterung statvfs@openssh.com (OpenSSH). Kennt der
//     Server sie nicht, wird gar nicht gefragt (keine Anzeige, keine
//     Meldung, kein Log). Scheitert die Anfrage trotz Erweiterung, bleibt
//     die Anzeige für diese Verbindung aus. Kein Exec, kein df.
//   - Lokaler PC: statfs (Linux) bzw. GetDiskFreeSpaceEx (Windows, ohne
//     Fehlerdialog bei leeren Wechsellaufwerken); andere Systeme zeigen
//     nichts (filemanager_space_*.go).
//
// Die Werte vom Server sind nicht vertrauenswürdig: pkg/sftp rechnet in
// TotalSpace/FreeSpace ungeprüft (Überlauf) und mit Bfree statt Bavail -
// beides wird hier NICHT benutzt. computeFreeSpace rechnet selbst:
// Blockgröße Frsize (bei 0 Bsize), Bavail (für normale Benutzer frei),
// Multiplikation mit bits.Mul64 (Überlauf = keine Anzeige), Blocks == 0
// oder Bavail > Blocks = keine Anzeige, Prozent aus den Blockzahlen.
//
// Abgefragt wird nach jedem erfolgreichen Einlesen in einem eigenen
// Kommando (tui_filemanager_auto.go); das Einlesen wartet nie darauf, und
// je Fenster läuft höchstens eine Abfrage (ein hängender Netzpfad stapelt
// keine Anfragen).
//
// @author Kurt Ingwer
// @date   2026-12-02 19:15
package main

import (
	"math/bits"
	"strconv"
	"sync/atomic"
)

// fmSpace ist der freie Platz eines Dateisystems in Bytes.
type fmSpace struct {
	// Für normale Benutzer frei (Bavail * Blockgröße)
	free uint64
	// Gesamtgröße (Blocks * Blockgröße)
	total uint64
	// Anteil frei in Prozent (0-100, aus den Blockzahlen)
	percent int
}

// spaceReporter ist ein Dateisystem, das den freien Platz melden kann
// (optional wie noReplaceRenamer: sftpFS und localFS; Test-Fakes nicht).
type spaceReporter interface {
	// FreeSpace liefert den freien Platz des Dateisystems, auf dem p liegt;
	// false = keine Anzeige (nicht unterstützt, Fehler, unplausible Werte)
	FreeSpace(p string) (fmSpace, bool)
}

// fmPanelSpace ist der Zustand der Platzanzeige eines Fensters.
type fmPanelSpace struct {
	// Zuletzt gemeldeter Wert und sein Pfad (ok=false = keine Anzeige)
	value fmSpace
	ok    bool
	path  string
	// Läuft eine Abfrage? (höchstens eine je Fenster)
	busy bool
	// Laufende Nummer der Abfrage (ältere Ergebnisse werden verworfen)
	seq int
	// Nummer der Verbindung des Fensters (steigt beim Neuverbinden): Ein
	// Ergebnis der alten Verbindung wird verworfen und neu gefragt
	conn int
}

// clear verwirft den angezeigten Wert (anderes Verzeichnis). Eine laufende
// Abfrage bleibt vermerkt; ihr Ergebnis wird über den Pfad verworfen.
//
// @date   2026-12-01 20:20
func (s *fmPanelSpace) clear() {
	s.value, s.ok, s.path = fmSpace{}, false, ""
}

// newConnection vermerkt eine neue Verbindung des Fensters (Neuverbinden):
// Wert verwerfen, Verbindungsnummer erhöhen und eine noch laufende Abfrage
// der alten Verbindung freigeben - deren Ergebnis wird über conn bzw. seq
// verworfen, die nächste Abfrage geht an die neue Verbindung.
//
// @date   2026-12-02 19:15
func (s *fmPanelSpace) newConnection() {
	s.clear()
	s.conn++
	s.busy = false
}

// computeFreeSpace rechnet statvfs-Werte in Bytes um (siehe Dateikopf).
// Alle Eingaben gelten als nicht vertrauenswürdig.
//
// @param bavail - freie Blöcke für normale Benutzer
// @param blocks - Blöcke insgesamt
// @param frsize - Fragmentgröße (Einheit von blocks/bavail; 0 = bsize)
// @param bsize - Blockgröße
// @return fmSpace - frei/gesamt/Prozent
// @return bool - false = keine Anzeige (unplausibel oder Überlauf)
// @date   2026-12-01 20:20
func computeFreeSpace(bavail, blocks, frsize, bsize uint64) (fmSpace, bool) {
	unit := frsize
	if unit == 0 {
		unit = bsize
	}
	if unit == 0 || blocks == 0 || bavail > blocks {
		return fmSpace{}, false
	}
	hiFree, free := bits.Mul64(bavail, unit)
	hiTotal, total := bits.Mul64(blocks, unit)
	if hiFree != 0 || hiTotal != 0 {
		return fmSpace{}, false
	}
	// bavail*100/blocks ohne Überlauf: hi < blocks, weil bavail <= blocks
	hi, lo := bits.Mul64(bavail, 100)
	percent, _ := bits.Div64(hi, lo, blocks)
	return fmSpace{free: free, total: total, percent: int(percent)}, true
}

// formatSpaceSize liefert eine Größe wie der mc in der Platzanzeige:
// "512B", "9.3G", "19G" (Basis 1024, immer abgerundet; unter 10 mit einer
// Nachkommastelle). Gerechnet wird nur mit Ganzzahlen: float64 rundete am
// oberen Rand auf (MaxUint64 erschien als "16E" statt "15E",
// Review 2026-12-02).
//
// @param n - Größe in Bytes
// @return string - Anzeige
// @date   2026-12-02 19:15
func formatSpaceSize(n uint64) string {
	if n < 1024 {
		return strconv.FormatUint(n, 10) + "B"
	}
	units := []string{"K", "M", "G", "T", "P", "E"}
	shift, unit := uint(0), ""
	for _, u := range units {
		shift += 10
		unit = u
		if n>>shift < 1024 {
			break
		}
	}
	whole := n >> shift
	if whole >= 10 {
		return strconv.FormatUint(whole, 10) + unit
	}
	// Zehntel: (n * 10) >> shift mit 128 Bit, damit nichts überläuft
	// (shift ist höchstens 60, das Ergebnis kleiner als 100)
	hi, lo := bits.Mul64(n, 10)
	tenths := hi<<(64-shift) | lo>>shift
	return strconv.FormatUint(tenths/10, 10) + "." + strconv.FormatUint(tenths%10, 10) + unit
}

// text liefert die Anzeige "frei/gesamt (Prozent%)".
//
// @return string - z. B. "9.3G/19G (47%)"
// @date   2026-12-01 20:20
func (s fmSpace) text() string {
	return formatSpaceSize(s.free) + "/" + formatSpaceSize(s.total) + " (" + strconv.Itoa(s.percent) + "%)"
}

// sftpStatVFSExtension - Name der SFTP-Erweiterung für den freien Platz
const sftpStatVFSExtension = "statvfs@openssh.com"

// sftpSpaceState merkt sich je Verbindung, ob die Platzanzeige aus ist
// (Fehler trotz Erweiterung).
type sftpSpaceState struct {
	off atomic.Bool
}

// FreeSpace fragt den freien Platz per statvfs@openssh.com ab. Ohne die
// Erweiterung wird nichts gesendet; ein Fehler schaltet die Anzeige für
// diese Verbindung ab (eine neue Verbindung versucht es wieder).
//
// @param p - Pfad auf dem Server
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige
// @date   2026-12-01 20:20
func (s *sftpFS) FreeSpace(p string) (fmSpace, bool) {
	if s == nil || s.Client == nil || s.space.off.Load() {
		return fmSpace{}, false
	}
	if _, ok := s.Client.HasExtension(sftpStatVFSExtension); !ok {
		return fmSpace{}, false
	}
	st, err := s.Client.StatVFS(p)
	if err != nil || st == nil {
		s.space.off.Store(true)
		return fmSpace{}, false
	}
	return computeFreeSpace(st.Bavail, st.Blocks, st.Frsize, st.Bsize)
}

// FreeSpace liefert den freien Platz eines lokalen Pfads; die
// Windows-Laufwerksliste "/" hat keinen.
//
// @param p - Fensterpfad
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige
// @date   2026-12-01 20:20
func (l *localFS) FreeSpace(p string) (fmSpace, bool) {
	native, err := l.native(p)
	if err != nil {
		return fmSpace{}, false
	}
	return localFreeSpace(native)
}

// fmQueryFreeSpace fragt den freien Platz ab, wenn das Dateisystem es kann.
//
// @param fsys - Dateisystem des Fensters
// @param p - Pfad
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige
// @date   2026-12-01 20:20
func fmQueryFreeSpace(fsys remoteFS, p string) (fmSpace, bool) {
	reporter, ok := fsys.(spaceReporter)
	if !ok {
		return fmSpace{}, false
	}
	return reporter.FreeSpace(p)
}

// localSpaceFromBytes rechnet Byte-Angaben (Windows) wie statvfs mit
// Blockgröße 1 um: frei > gesamt oder gesamt 0 = keine Anzeige.
//
// @param avail - für den Aufrufer frei
// @param total - Gesamtgröße
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige
// @date   2026-12-01 20:20
func localSpaceFromBytes(avail, total uint64) (fmSpace, bool) {
	return computeFreeSpace(avail, total, 1, 0)
}
