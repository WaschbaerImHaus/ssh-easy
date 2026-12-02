// Paket main - Tests: freier Platz nach dem Neuverbinden (Build 93, Teil 5)
//
// Review 2026-12-02: Eine Platzabfrage der ALTEN Verbindung darf nach dem
// Neuverbinden nicht mehr zählen, und die Abfrage darf nicht ewig als
// "läuft" hängen bleiben (sonst fragt das Fenster nie wieder). Dazu gibt es
// fmPanelSpace.conn (Nummer der Verbindung), fmSpaceMsg.conn und
// fmPanelSpace.newConnection(). Geprüft wird:
//   - fmAdoptReconnect gibt eine laufende Abfrage frei, erhöht conn und
//     löscht den Wert
//   - ein altes Ergebnis (richtige Nummer, alte Verbindung) wird nicht
//     angezeigt und löst eine neue Abfrage an der neuen Verbindung aus
//   - ein altes Ergebnis mit veralteter Nummer ändert nichts, auch nicht busy
//   - Neuverbinden mit Passwort über den Dialog: danach fragt das Fenster an
//     der neuen Verbindung
//   - Neuverbinden mit Lesefehler: busy ist frei, das nächste erfolgreiche
//     Einlesen fragt wieder
//
// @author Kurt Ingwer
// @date   2026-12-02 19:40
package main

import (
	"os"
	"testing"
)

// b93NewSpaceFS erzeugt ein b93SpaceFS mit dem Baum b93Tree() und gültigem Platz.
func b93NewSpaceFS(percent int) *b93SpaceFS {
	fsys := &b93SpaceFS{b93AutoFS: &b93AutoFS{memFS: b93Tree()}}
	fsys.setSpace(fmSpace{free: uint64(percent) << 20, total: 100 << 20, percent: percent}, true)
	return fsys
}

// b93ReconnectModel öffnet den Datei-Manager mit b93SpaceFS links, der
// Verbindungsfunktion c (Neuverbinden über reScript) und rechts memFS.
func b93ReconnectModel(t *testing.T, left *b93SpaceFS, script func(password string) (remoteFS, error)) (AppModel, *b93Connector) {
	t.Helper()
	conn := &b93Connector{left: left, right: &b93AutoFS{memFS: newMemFS("/srv/b")}, reScript: script}
	return b93OpenConn(t, conn), conn
}

// TestSpaceReconnectReleasesRunningQuery - (1) Läuft eine Abfrage (busy, seq
// 4) und wird neu verbunden, ist busy danach frei, conn ist 1 und der Wert
// der alten Verbindung gelöscht. Die Nummer seq bleibt (ältere Ergebnisse
// werden darüber verworfen).
func TestSpaceReconnectReleasesRunningQuery(t *testing.T) {
	m, _ := b93SpaceModel(t)
	p := &m.fm.panels[0]
	p.space.busy, p.space.seq = true, 4
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 1, total: 2, percent: 50}, true, p.path
	if p.space.conn != 0 {
		t.Fatalf("conn vor dem Neuverbinden = %d, erwartet 0", p.space.conn)
	}
	fresh := b93NewSpaceFS(30)
	m.fmAdoptReconnect(fmDirLoadedMsg{side: 0, newFS: fresh})
	s := m.fm.panels[0].space
	if s.busy || s.conn != 1 || s.ok || s.path != "" || s.value != (fmSpace{}) || s.seq != 4 {
		t.Errorf("space nach dem Neuverbinden = %+v", s)
	}
	if m.fm.panels[0].fs != remoteFS(fresh) {
		t.Error("neue Verbindung nicht im Fenster")
	}
	// Ein zweites Neuverbinden zählt weiter
	m.fmAdoptReconnect(fmDirLoadedMsg{side: 0, newFS: b93NewSpaceFS(20)})
	if m.fm.panels[0].space.conn != 2 {
		t.Errorf("conn nach dem zweiten Neuverbinden = %d, erwartet 2", m.fm.panels[0].space.conn)
	}
	// Das andere Fenster bleibt unberührt
	if m.fm.panels[1].space.conn != 0 {
		t.Errorf("conn des anderen Fensters = %d", m.fm.panels[1].space.conn)
	}
}

// TestSpaceNewConnectionUnit - fmPanelSpace.newConnection allein: Wert weg,
// conn + 1, busy frei, seq unverändert.
func TestSpaceNewConnectionUnit(t *testing.T) {
	s := fmPanelSpace{value: fmSpace{free: 9}, ok: true, path: "/x", busy: true, seq: 4, conn: 2}
	s.newConnection()
	if s.ok || s.path != "" || s.value != (fmSpace{}) || s.busy || s.seq != 4 || s.conn != 3 {
		t.Errorf("newConnection: %+v", s)
	}
}

// TestSpaceOldResultAfterReconnectIsDiscarded - (2) Ein altes Ergebnis (die
// Nummer passt noch, conn ist 0) wird nach dem Neuverbinden NICHT angezeigt;
// stattdessen läuft eine neue Abfrage an der NEUEN Verbindung (nie an der
// alten).
func TestSpaceOldResultAfterReconnectIsDiscarded(t *testing.T) {
	m, old := b93SpaceModel(t)
	cmd := m.fmSpaceCmd(0)
	if cmd == nil {
		t.Fatal("keine Abfrage")
	}
	msg, ok := b93Pick[fmSpaceMsg](b93Msgs(t, cmd))
	if !ok || msg.conn != 0 {
		t.Fatalf("Ergebnis %+v (%v)", msg, ok)
	}
	fresh := b93NewSpaceFS(30)
	m.fmAdoptReconnect(fmDirLoadedMsg{side: 0, newFS: fresh})
	oldCalls := old.calls.Load()
	if m.fm.panels[0].space.seq != msg.seq {
		t.Fatalf("Ausgangslage: seq %d, Ergebnis %d", m.fm.panels[0].space.seq, msg.seq)
	}
	m, out := b93Send(t, m, msg)
	s := m.fm.panels[0].space
	if s.ok || s.value != (fmSpace{}) {
		t.Errorf("Wert der alten Verbindung übernommen: %+v", s)
	}
	next, ok := b93Pick[fmSpaceMsg](out)
	if !ok || next.conn != 1 || next.seq != msg.seq+1 || !s.busy {
		t.Fatalf("keine neue Abfrage an der neuen Verbindung: %+v (%v), busy %v", next, ok, s.busy)
	}
	if fresh.calls.Load() != 1 || old.calls.Load() != oldCalls {
		t.Errorf("Abfragen: neu %d (erwartet 1), alt +%d (erwartet 0)", fresh.calls.Load(), old.calls.Load()-oldCalls)
	}
	// Das neue Ergebnis zählt und zeigt den Wert der neuen Verbindung
	m, _ = b93Send(t, m, next)
	if s := m.fm.panels[0].space; !s.ok || s.value.percent != 30 || s.busy {
		t.Errorf("space = %+v, erwartet Wert der neuen Verbindung (30 %%)", s)
	}
}

// TestSpaceStaleSeqAfterReconnectChangesNothing - (3) Ein altes Ergebnis mit
// veralteter Nummer ändert nach dem Neuverbinden nichts, auch busy nicht
// (die neue Abfrage läuft weiter).
func TestSpaceStaleSeqAfterReconnectChangesNothing(t *testing.T) {
	m, _ := b93SpaceModel(t)
	old, _ := b93Pick[fmSpaceMsg](b93Msgs(t, m.fmSpaceCmd(0)))
	m.fmAdoptReconnect(fmDirLoadedMsg{side: 0, newFS: b93NewSpaceFS(30)})
	cmd := m.fmSpaceCmd(0)
	if cmd == nil || !m.fm.panels[0].space.busy {
		t.Fatal("neue Abfrage startet nicht")
	}
	before := m.fm.panels[0].space
	if before.seq != old.seq+1 {
		t.Fatalf("seq %d, erwartet %d", before.seq, old.seq+1)
	}
	m, out := b93Send(t, m, old)
	if len(out) != 0 || m.fm.panels[0].space != before {
		t.Errorf("veraltete Nummer: Nachrichten %v, space %+v -> %+v", out, before, m.fm.panels[0].space)
	}
	if !m.fm.panels[0].space.busy {
		t.Error("veraltetes Ergebnis hat die laufende Abfrage freigegeben")
	}
}

// TestSpaceAfterPasswordReconnect - (4) Neuverbinden mit Passwort über den
// Dialog: nach dem erfolgreichen fmDirLoadedMsg läuft die Platzabfrage an der
// NEUEN Verbindung (busy true), nicht an der alten; die Anzeige gehört danach
// der neuen Verbindung.
func TestSpaceAfterPasswordReconnect(t *testing.T) {
	old := b93NewSpaceFS(50)
	fresh := b93NewSpaceFS(30)
	var passwords []string
	m, conn := b93ReconnectModel(t, old, func(password string) (remoteFS, error) {
		passwords = append(passwords, password)
		if password == "" {
			return nil, authFailure
		}
		return fresh, nil
	})
	old.lost.Store(true)
	m = pressRun(t, m, "ctrl+r")
	if m.fm.dialog != fmDialogReconnect {
		t.Fatalf("Dialog = %v (Meldung %q)", m.fm.dialog, m.fm.message)
	}
	if m.fm.panels[0].space.busy {
		t.Fatal("Platzabfrage läuft schon vor dem Neuverbinden")
	}
	oldCalls := old.calls.Load()
	m = typeText(t, m, "geheim")
	updated, cmd := m.Update(fmKey("enter"))
	m = updated.(AppModel)
	msgs := b93Msgs(t, cmd)
	loaded, ok := b93Pick[fmDirLoadedMsg](msgs)
	if !ok || loaded.newFS != remoteFS(fresh) || loaded.err != nil {
		t.Fatalf("Ergebnis %+v (%v)", loaded, ok)
	}
	m, out := b93Send(t, m, loaded)
	if len(passwords) != 2 || passwords[1] != "geheim" || conn.calls.Load() < 3 {
		t.Errorf("Passwörter %v, Verbindungen %d", passwords, conn.calls.Load())
	}
	space, ok := b93Pick[fmSpaceMsg](out)
	if !ok || space.conn != 1 || !m.fm.panels[0].space.busy {
		t.Fatalf("keine Abfrage an der neuen Verbindung: %+v (%v), busy %v", space, ok, m.fm.panels[0].space.busy)
	}
	if fresh.calls.Load() != 1 || old.calls.Load() != oldCalls {
		t.Errorf("Abfragen: neu %d, alt +%d", fresh.calls.Load(), old.calls.Load()-oldCalls)
	}
	m, _ = b93Send(t, m, space)
	if s := m.fm.panels[0].space; !s.ok || s.value.percent != 30 {
		t.Errorf("space = %+v", s)
	}
	if m.fm.panels[0].fs != remoteFS(fresh) {
		t.Error("neue Verbindung nicht im Fenster")
	}
}

// TestSpaceReconnectThenReadError - (5) Neuverbinden gelingt, aber das Lesen
// scheitert: busy ist trotzdem frei (es gibt keine Abfrage, die es wieder
// freigäbe), conn zählt, und das nächste erfolgreiche Einlesen fragt wieder.
func TestSpaceReconnectThenReadError(t *testing.T) {
	old := b93NewSpaceFS(50)
	fresh := b93NewSpaceFS(30)
	m, _ := b93ReconnectModel(t, old, func(password string) (remoteFS, error) { return fresh, nil })
	// Eine Abfrage der alten Verbindung läuft noch (hängt)
	m.fm.panels[0].space.busy, m.fm.panels[0].space.seq = true, 7
	old.lost.Store(true)
	fresh.setErr(os.ErrPermission)
	// Strg+R: neu verbinden, Lesen scheitert
	updated, cmd := m.Update(fmKey("ctrl+r"))
	m = updated.(AppModel)
	loaded, ok := b93Pick[fmDirLoadedMsg](b93Msgs(t, cmd))
	if !ok || loaded.newFS != remoteFS(fresh) || loaded.err == nil {
		t.Fatalf("Ergebnis %+v (%v)", loaded, ok)
	}
	m, out := b93Send(t, m, loaded)
	s := m.fm.panels[0].space
	if s.busy || s.conn != 1 || s.ok {
		t.Errorf("space nach Neuverbinden + Lesefehler = %+v", s)
	}
	if b93Count[fmSpaceMsg](out) != 0 {
		t.Error("Platzabfrage trotz Lesefehler")
	}
	if m.fm.message == "" {
		t.Error("Lesefehler nicht gemeldet")
	}
	// Das nächste erfolgreiche Einlesen fragt wieder
	fresh.setErr(nil)
	updated, cmd = m.Update(fmKey("ctrl+r"))
	m = updated.(AppModel)
	loaded, ok = b93Pick[fmDirLoadedMsg](b93Msgs(t, cmd))
	if !ok || loaded.err != nil {
		t.Fatalf("zweites Einlesen: %+v (%v)", loaded, ok)
	}
	m, out = b93Send(t, m, loaded)
	space, ok := b93Pick[fmSpaceMsg](out)
	if !ok || space.conn != 1 || !m.fm.panels[0].space.busy {
		t.Fatalf("nächstes Einlesen fragt nicht wieder: %+v (%v)", space, ok)
	}
	m, _ = b93Send(t, m, space)
	if s := m.fm.panels[0].space; !s.ok || s.value.percent != 30 || s.busy {
		t.Errorf("space = %+v", s)
	}
}

// TestSpaceAutoReadAfterReconnect - Das automatische Einlesen fragt nach dem
// Neuverbinden ebenfalls an der neuen Verbindung (und nicht mehr "busy" der
// alten).
func TestSpaceAutoReadAfterReconnect(t *testing.T) {
	m, _ := b93SpaceModel(t)
	m.fm.panels[0].space.busy = true // hängende Abfrage der alten Verbindung
	fresh := b93NewSpaceFS(30)
	m.fmAdoptReconnect(fmDirLoadedMsg{side: 0, newFS: fresh})
	m, _ = b93Arm(t, m)
	_, out := b93Cycle(t, m, 0)
	if space, ok := b93Pick[fmSpaceMsg](out); !ok || space.conn != 1 || fresh.calls.Load() != 1 {
		t.Errorf("Auto-Einlesen fragt nicht an der neuen Verbindung: %+v (%v), Aufrufe %d", space, ok, fresh.calls.Load())
	}
}
