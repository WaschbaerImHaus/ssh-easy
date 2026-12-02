// Paket main - Tests: automatisches Neueinlesen und freier Platz im Ablauf
// (Build 93, Teil 3)
//
// Nutzerwunsch 2026-11-30: "je nach verbindungsgeschwindigkeit und
// verzeichnisgröße periodisch die dateiliste aktualisieren ohne die position
// des cursors zu verändern." Geprüft wird der Ablauf aus
// tui_filemanager_auto.go über AppModel.Update:
//   - fmAutoInterval (10 x Lesedauer, 5 s bis 60 s, Überlauf)
//   - Start der Zeitgeber-Ketten (fmAutoArmMsg), Ein-Fenster-Modus, Schalter
//   - Tick nach dem Schließen des Datei-Managers (Sitzungsnummer), veraltete
//     Generation, veraltete Lesenummer, anderer Pfad
//   - Pause bei Dialog, Menü, Betrachter, Editor, Kopieren, Löschen, Einlesen
//     von Hand
//   - kein Neuverbinden, kein Passwortdialog; Meldung einmal; andere
//     Lesefehler; langsames Verzeichnis ("aus" bis zum Einlesen von Hand)
//   - Cursorregel im echten Ablauf (auch Strg+R), Markierungen, Filter
//   - Erfolg löscht keine Meldung und schreibt nichts in die Konfiguration
//   - Platzabfrage (fmSpaceMsg): höchstens eine je Fenster, veraltete
//     Ergebnisse verworfen, Laufwerksliste ohne Anzeige
//
// Testaufbau: runCmd verwirft die neuen Nachrichten (isFileManagerMsg kennt
// sie bewusst nicht, sonst würde jeder alte Test auf echte Zeitgeber warten).
// Die Kette wird deshalb von Hand zugestellt (b93Send). Die Intervalle sind
// im Test auf 1-2 ms verkürzt (b93Model), damit ein Zeitgeber-Kommando hier
// nie 5 s blockiert; b93Msgs bricht nach 3 s mit einem Fehler ab.
//
// @author Kurt Ingwer
// @date   2026-12-02 13:12
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// --- Testdoubles ---

// b93AutoFS ist ein memFS mit schaltbarem Verbindungsverlust und Lesefehler.
type b93AutoFS struct {
	*memFS
	lost  atomic.Bool
	reads atomic.Int32
	mu    sync.Mutex
	err   error
}

// setErr setzt den Fehler, den ReadDir liefert (nil = gesund).
func (f *b93AutoFS) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *b93AutoFS) connectionLost() bool { return f.lost.Load() }

func (f *b93AutoFS) ReadDir(p string) ([]os.FileInfo, error) {
	f.reads.Add(1)
	if f.lost.Load() {
		return nil, errConnectionLost
	}
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.memFS.ReadDir(p)
}

// b93SpaceFS meldet zusätzlich freien Platz (ist damit ein spaceReporter).
type b93SpaceFS struct {
	*b93AutoFS
	calls atomic.Int32
	mu2   sync.Mutex
	value fmSpace
	ok    bool
}

func (f *b93SpaceFS) FreeSpace(p string) (fmSpace, bool) {
	f.calls.Add(1)
	f.mu2.Lock()
	defer f.mu2.Unlock()
	return f.value, f.ok
}

// setSpace setzt die Antwort der Platzabfrage.
func (f *b93SpaceFS) setSpace(v fmSpace, ok bool) {
	f.mu2.Lock()
	f.value, f.ok = v, ok
	f.mu2.Unlock()
}

// b93Tree erzeugt /home/a mit: projekt/ (main.go), a.jpg, b.txt, notiz.txt,
// zeta.txt. Sichtbare Reihenfolge: .., projekt, a.jpg, b.txt, notiz.txt,
// zeta.txt (Index 0 bis 5).
func b93Tree() *memFS {
	fsys := newMemFS("/home/a")
	fsys.addFile("/home/a/projekt/main.go", "package main", 0o644, copyTestTime)
	for _, name := range []string{"a.jpg", "b.txt", "notiz.txt", "zeta.txt"} {
		fsys.addFile("/home/a/"+name, "x", 0o644, copyTestTime)
	}
	return fsys
}

// b93Add legt eine Datei in /home/a an (unter der Sperre des memFS).
func b93Add(fsys *memFS, name string) {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	fsys.nodes["/home/a/"+name] = &memNode{mode: 0o644, data: []byte("neu"), modTime: copyTestTime}
}

// b93AddDir legt ein Verzeichnis in /home/a an.
func b93AddDir(fsys *memFS, name string) {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	fsys.nodes["/home/a/"+name] = &memNode{mode: fs.ModeDir | 0o755, modTime: copyTestTime}
}

// b93Del entfernt einen Eintrag aus /home/a.
func b93Del(fsys *memFS, name string) {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	delete(fsys.nodes, "/home/a/"+name)
}

// b93Connector ersetzt m.fmConnect: zählt Aufrufe, liefert für "Links" erst
// left, bei weiteren Verbindungen reLeft.
type b93Connector struct {
	left, right, reLeft remoteFS
	calls               atomic.Int32
	leftCalls           atomic.Int32
	// reScript (optional) ersetzt reLeft: Antwort auf jeden Neuverbindungs-
	// versuch der linken Seite (Passwort "" = Auto-Auth)
	reScript func(password string) (remoteFS, error)
}

func (c *b93Connector) connect(conn Connection, password string) (remoteFS, error) {
	c.calls.Add(1)
	if conn.Name == "Links" {
		if c.leftCalls.Add(1) > 1 {
			if c.reScript != nil {
				return c.reScript(password)
			}
			if c.reLeft != nil {
				return c.reLeft, nil
			}
		}
		return c.left, nil
	}
	return c.right, nil
}

// b93Fast verkürzt die Intervalle für die Dauer des Tests.
func b93Fast(t *testing.T) {
	t.Helper()
	oldMin, oldMax, oldFactor, oldRead := fmAutoMinInterval, fmAutoMaxInterval, fmAutoFactor, fmAutoMaxRead
	fmAutoMinInterval, fmAutoMaxInterval = time.Millisecond, 2*time.Millisecond
	t.Cleanup(func() {
		fmAutoMinInterval, fmAutoMaxInterval, fmAutoFactor, fmAutoMaxRead = oldMin, oldMax, oldFactor, oldRead
	})
}

// b93OpenConn öffnet den Datei-Manager (links "Links", rechts "Rechts") mit
// beliebigen Dateisystemen; die Intervalle sind verkürzt. Die Platzabfrage
// aus dem Öffnen ist in runCmd verloren gegangen: busy wird zurückgesetzt.
func b93OpenConn(t *testing.T, conn *b93Connector) AppModel {
	t.Helper()
	b93Fast(t)
	m := newListTestModel(t, "Links", "Rechts")
	m.connections[1].Host = "10.0.0.2"
	m.fmConnect = conn.connect
	m.termWidth, m.termHeight = 100, 30
	m = openPick(t, m)
	m = pickSide(t, m, "Links")
	m = pickSide(t, m, "Rechts")
	if m.state != ViewFileManager {
		t.Fatalf("state = %v (%q)", m.state, m.fm.message)
	}
	for i := range m.fm.panels {
		m.fm.panels[i].space.busy = false
	}
	return m
}

// b93Model öffnet den Datei-Manager mit gesunden b93AutoFS links und rechts.
func b93Model(t *testing.T) (AppModel, *b93AutoFS, *b93AutoFS) {
	t.Helper()
	left := &b93AutoFS{memFS: b93Tree()}
	right := &b93AutoFS{memFS: newMemFS("/srv/b")}
	return b93OpenConn(t, &b93Connector{left: left, right: right}), left, right
}

// b93Msgs führt ein Kommando aus (Sammelkommandos einzeln) und liefert die
// Nachrichten. Hängt es länger als 3 s (echter Zeitgeber), scheitert der Test.
func b93Msgs(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if batch, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, c := range batch {
				out = append(out, b93Msgs(t, c)...)
			}
			return out
		}
		if msg == nil {
			return nil
		}
		return []tea.Msg{msg}
	case <-time.After(3 * time.Second):
		t.Fatal("Kommando hängt länger als 3 s (Zeitgeber mit echtem Intervall?)")
	}
	return nil
}

// b93Send stellt eine Nachricht zu und führt das Folgekommando aus.
func b93Send(t *testing.T, m AppModel, msg tea.Msg) (AppModel, []tea.Msg) {
	t.Helper()
	updated, cmd := m.Update(msg)
	m = updated.(AppModel)
	return m, b93Msgs(t, cmd)
}

// b93Pick liefert die erste Nachricht des Typs T.
func b93Pick[T any](msgs []tea.Msg) (T, bool) {
	for _, msg := range msgs {
		if v, ok := msg.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

// b93Count zählt die Nachrichten des Typs T.
func b93Count[T any](msgs []tea.Msg) int {
	n := 0
	for _, msg := range msgs {
		if _, ok := msg.(T); ok {
			n++
		}
	}
	return n
}

// b93Arm startet die Ketten (Zustellung von Hand) und liefert die Ticks.
func b93Arm(t *testing.T, m AppModel) (AppModel, []fmAutoTickMsg) {
	t.Helper()
	m, msgs := b93Send(t, m, fmAutoArmMsg{session: m.fm.session})
	var ticks []fmAutoTickMsg
	for _, msg := range msgs {
		if tick, ok := msg.(fmAutoTickMsg); ok {
			ticks = append(ticks, tick)
		}
	}
	return m, ticks
}

// b93TickOf liefert den Zeitgeber der aktuellen Generation einer Seite.
func b93TickOf(m AppModel, side int) fmAutoTickMsg {
	return fmAutoTickMsg{session: m.fm.session, side: side, gen: m.fm.panels[side].auto.tickGen}
}

// b93Cycle führt einen vollständigen Durchlauf aus: Tick -> Lesen ->
// Ergebnis. Liefert das Modell und die Nachrichten NACH dem Ergebnis (nächster
// Zeitgeber, Platzabfrage). Der Tick muss ein Lesen auslösen.
func b93Cycle(t *testing.T, m AppModel, side int) (AppModel, []tea.Msg) {
	t.Helper()
	m, msgs := b93Send(t, m, b93TickOf(m, side))
	read, ok := b93Pick[fmAutoReadMsg](msgs)
	if !ok {
		t.Fatalf("Tick löst kein Einlesen aus: %v", msgs)
	}
	return b93Send(t, m, read)
}

// b93CursorOn setzt den Cursor eines Fensters auf den Namen (Versatz so, dass
// der Cursor sichtbar ist) und liefert die Bildschirmzeile.
func b93CursorOn(t *testing.T, p *filePanel, name string, offset, rows int) int {
	t.Helper()
	for i, e := range p.entries {
		if e.name == name {
			p.cursor = i
			p.offset = scrollOffset(len(p.entries), i, offset, rows)
			return p.cursor - p.offset
		}
	}
	t.Fatalf("%q nicht in %v", name, entryNames(*p))
	return 0
}

// b93Press sendet Tasten wie press, kennt aber auch Einfg und Strg+R (fmKey).
func b93Press(t *testing.T, m AppModel, keys ...string) AppModel {
	t.Helper()
	for _, key := range keys {
		updated, _ := m.Update(fmKey(key))
		m = updated.(AppModel)
	}
	return m
}

// b93LeftNames liefert die Namen im linken Fenster.
func b93LeftNames(m AppModel) string { return strings.Join(entryNames(m.fm.panels[0]), ",") }

// --- Intervall ---

// TestFMAutoInterval - 10 x Lesedauer, mindestens 5 s, höchstens 60 s;
// negative Dauer und Dauern nahe MaxInt64 laufen nicht über (Randfälle).
func TestFMAutoInterval(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want time.Duration
	}{
		{0, 5 * time.Second},
		{-time.Second, 5 * time.Second},
		{100 * time.Millisecond, 5 * time.Second},
		{499 * time.Millisecond, 5 * time.Second},
		{700 * time.Millisecond, 7 * time.Second},
		{3 * time.Second, 30 * time.Second},
		{6 * time.Second, 60 * time.Second},
		{6001 * time.Millisecond, 60 * time.Second},
		{15 * time.Second, 60 * time.Second},
		{time.Hour, 60 * time.Second},
		{time.Duration(1<<63 - 1), 60 * time.Second},
	}
	for _, c := range cases {
		if got := fmAutoInterval(c.d); got != c.want {
			t.Errorf("fmAutoInterval(%v) = %v, erwartet %v", c.d, got, c.want)
		}
	}
	if fmAutoMaxRead != 15*time.Second {
		t.Errorf("fmAutoMaxRead = %v, erwartet 15 s", fmAutoMaxRead)
	}
}

// --- Start und Ende der Kette ---

// TestFMAutoArmStartsOneChainPerPanel - fmAutoArmMsg startet für beide
// Fenster eine neue Kette; jede Kette hat eine eigene Generation. Eine zweite
// Anmeldung macht die erste ungültig (ihr Zeitgeber tut nichts mehr).
func TestFMAutoArmStartsOneChainPerPanel(t *testing.T) {
	m, _, _ := b93Model(t)
	g0, g1 := m.fm.panels[0].auto.tickGen, m.fm.panels[1].auto.tickGen
	m, ticks := b93Arm(t, m)
	if len(ticks) != 2 || ticks[0].side == ticks[1].side {
		t.Fatalf("%d Zeitgeber, erwartet 2 (je Fenster einer): %v", len(ticks), ticks)
	}
	if m.fm.panels[0].auto.tickGen != g0+1 || m.fm.panels[1].auto.tickGen != g1+1 {
		t.Errorf("Generationen %d/%d, erwartet %d/%d", m.fm.panels[0].auto.tickGen, m.fm.panels[1].auto.tickGen, g0+1, g1+1)
	}
	for _, tick := range ticks {
		if tick.gen != m.fm.panels[tick.side].auto.tickGen || tick.session != m.fm.session {
			t.Errorf("Zeitgeber %+v passt nicht zum Zustand", tick)
		}
	}
	old := ticks[0]
	m, _ = b93Arm(t, m)
	if _, msgs := b93Send(t, m, old); len(msgs) != 0 {
		t.Errorf("Zeitgeber der alten Kette löst %v aus", msgs)
	}
}

// TestFMAutoArmSingleWindow - im Ein-Fenster-Modus gibt es nur eine Kette
// (das rechte Fenster ist nicht verbunden).
func TestFMAutoArmSingleWindow(t *testing.T) {
	b93Fast(t)
	m := openSingleManagerWith(t, newConnectRecorder().connect)
	m, ticks := b93Arm(t, m)
	if len(ticks) != 1 || ticks[0].side != 0 {
		t.Errorf("Zeitgeber = %v, erwartet genau einer für Seite 0", ticks)
	}
	if m.fm.panels[1].auto.tickGen != 0 {
		t.Error("Kette für das nicht verbundene Fenster gestartet")
	}
}

// TestFMAutoArmRefusedWhenOffOrStale - ausgeschalteter Schalter oder alte
// Sitzungsnummer: keine Kette, keine Generation verbraucht.
func TestFMAutoArmRefusedWhenOffOrStale(t *testing.T) {
	m, _, _ := b93Model(t)
	gen := m.fm.panels[0].auto.tickGen
	if _, msgs := b93Send(t, m, fmAutoArmMsg{session: m.fm.session + 1}); len(msgs) != 0 {
		t.Errorf("veraltete Sitzung startet %v", msgs)
	}
	m.fm.autoRefreshOff = true
	m, msgs := b93Send(t, m, fmAutoArmMsg{session: m.fm.session})
	if len(msgs) != 0 || m.fm.panels[0].auto.tickGen != gen {
		t.Errorf("Schalter aus: %v, Generation %d -> %d", msgs, gen, m.fm.panels[0].auto.tickGen)
	}
}

// TestFMAutoNoTickAfterClose - Tick, Ergebnis, Start und Platzabfrage aus der
// alten Sitzung bewirken nach dem Schließen des Datei-Managers nichts, auch
// nicht nach erneutem Öffnen (Sitzungsnummer): keine Nachricht, kein
// Zugriff aufs Dateisystem, keine Zustandsänderung.
func TestFMAutoNoTickAfterClose(t *testing.T) {
	m, left, _ := b93Model(t)
	m, ticks := b93Arm(t, m)
	m, msgs := b93Send(t, m, ticks[0])
	read, ok := b93Pick[fmAutoReadMsg](msgs)
	if !ok {
		t.Fatalf("kein Einlesen: %v", msgs)
	}
	stale := []tea.Msg{ticks[0], ticks[1], read, fmAutoArmMsg{session: read.session}, fmSpaceMsg{session: read.session, side: 0, seq: 1, path: "/home/a", ok: true}}
	m = press(t, m, "f10")
	if m.state != ViewList {
		t.Fatalf("state = %v nach F10", m.state)
	}
	reads := left.reads.Load()
	for round := 0; round < 2; round++ {
		for _, msg := range stale {
			var out []tea.Msg
			m, out = b93Send(t, m, msg)
			if len(out) != 0 {
				t.Errorf("Runde %d: %T nach dem Schließen löst %v aus", round, msg, out)
			}
		}
		if n := left.reads.Load(); n != reads {
			t.Errorf("Runde %d: %d zusätzliche Lesezugriffe nach dem Schließen", round, n-reads)
		}
		if m.state == ViewFileManager {
			t.Fatal("Datei-Manager durch alte Nachricht wieder offen")
		}
		if round == 0 {
			m = openPick(t, m)
		}
	}
	// Datei-Manager wirklich neu geöffnet und neu gestartet: Die neue Kette hat
	// dieselbe Generation (1) wie die alte; nur die Sitzungsnummer unterscheidet
	// den alten Zeitgeber vom neuen
	m, _, _ = openMenuAfterReopen(t, m)
	b93Fast(t)
	m, fresh := b93Arm(t, m)
	if len(fresh) != 2 || fresh[0].gen != ticks[0].gen {
		t.Fatalf("Ausgangslage: neue Zeitgeber %v, alter %+v", fresh, ticks[0])
	}
	for _, msg := range stale[:3] {
		var out []tea.Msg
		m, out = b93Send(t, m, msg)
		if len(out) != 0 {
			t.Errorf("alte Sitzung nach erneutem Öffnen: %T löst %v aus", msg, out)
		}
	}
}

// TestFMAutoSwitchOffStopsChain - Schalter aus: fmToggleAutoRefresh macht
// alle Ketten ungültig (ihr Zeitgeber tut nichts) und meldet "ausgeschaltet";
// Einschalten startet neu und meldet "eingeschaltet".
func TestFMAutoSwitchOffStopsChain(t *testing.T) {
	m, left, _ := b93Model(t)
	m, ticks := b93Arm(t, m)
	updated, cmd := m.fmToggleAutoRefresh()
	m = updated.(AppModel)
	if cmd != nil {
		t.Errorf("Ausschalten liefert ein Kommando: %v", b93Msgs(t, cmd))
	}
	if !m.fm.autoRefreshOff || m.fm.message != m.tr(txtFMAutoRefreshOff) {
		t.Errorf("aus = %v, Meldung %q", m.fm.autoRefreshOff, m.fm.message)
	}
	reads := left.reads.Load()
	for _, tick := range ticks {
		if _, msgs := b93Send(t, m, tick); len(msgs) != 0 {
			t.Errorf("Zeitgeber nach dem Ausschalten löst %v aus", msgs)
		}
	}
	// Auch ein neu gebildeter Zeitgeber der aktuellen Generation tut nichts
	if _, msgs := b93Send(t, m, b93TickOf(m, 0)); len(msgs) != 0 || left.reads.Load() != reads {
		t.Errorf("Zeitgeber bei ausgeschaltetem Schalter: %v", msgs)
	}
	updated, cmd = m.fmToggleAutoRefresh()
	m = updated.(AppModel)
	if m.fm.autoRefreshOff || m.fm.message != m.tr(txtFMAutoRefreshOn) {
		t.Errorf("an = %v, Meldung %q", !m.fm.autoRefreshOff, m.fm.message)
	}
	arm, ok := b93Pick[fmAutoArmMsg](b93Msgs(t, cmd))
	if !ok {
		t.Fatal("Einschalten startet die Kette nicht")
	}
	if _, msgs := b93Send(t, m, arm); b93Count[fmAutoTickMsg](msgs) != 2 {
		t.Errorf("nach dem Einschalten %d Zeitgeber, erwartet 2", b93Count[fmAutoTickMsg](msgs))
	}
}

// --- Lesen ---

// TestFMAutoTickReadsWithoutLoading - Ein Tick startet GENAU ein Einlesen,
// setzt panel.loading NICHT (sonst wären Enter/F3-F8 gesperrt) und plant den
// nächsten Zeitgeber erst NACH dem Ergebnis; das Ergebnis zeigt neue
// Einträge, die Meldung bleibt, und der freie Platz wird nicht gefragt
// (memFS kann es nicht).
func TestFMAutoTickReadsWithoutLoading(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	b93Add(left.memFS, "neu.txt")
	m.fm.message = "bleibt"
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	if len(msgs) != 1 || b93Count[fmAutoReadMsg](msgs) != 1 {
		t.Fatalf("Tick liefert %v, erwartet genau ein Einlesen (kein Zeitgeber davor)", msgs)
	}
	panel := m.fm.panels[0]
	if panel.loading {
		t.Error("panel.loading gesetzt - Enter/F3-F8 wären gesperrt")
	}
	if panel.auto.autoSeq == 0 || panel.auto.autoSeq != panel.auto.readSeq {
		t.Errorf("autoSeq %d, readSeq %d", panel.auto.autoSeq, panel.auto.readSeq)
	}
	m, msgs = b93Send(t, m, msgs[0])
	if want := "..,projekt,a.jpg,b.txt,neu.txt,notiz.txt,zeta.txt"; b93LeftNames(m) != want {
		t.Errorf("Liste = %s, erwartet %s", b93LeftNames(m), want)
	}
	if m.fm.panels[0].auto.autoSeq != 0 {
		t.Error("autoSeq nach dem Ergebnis nicht zurückgesetzt")
	}
	if len(msgs) != 1 || b93Count[fmAutoTickMsg](msgs) != 1 {
		t.Errorf("nach dem Ergebnis %v, erwartet genau der nächste Zeitgeber", msgs)
	}
	if tick, _ := b93Pick[fmAutoTickMsg](msgs); tick.gen != m.fm.panels[0].auto.tickGen || tick.side != 0 {
		t.Errorf("nächster Zeitgeber %+v passt nicht zur Kette", tick)
	}
	if m.fm.message != "bleibt" {
		t.Errorf("Meldung = %q, ein erfolgreiches Auto-Einlesen darf sie nicht löschen", m.fm.message)
	}
}

// TestFMAutoTickWhileReadRunning - Kommt ein zweiter Tick, während noch ein
// Einlesen läuft, startet er kein zweites: er plant nur neu.
func TestFMAutoTickWhileReadRunning(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Send(t, m, b93TickOf(m, 0))
	seq := m.fm.panels[0].auto.readSeq
	reads := left.reads.Load()
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	if b93Count[fmAutoReadMsg](msgs) != 0 || b93Count[fmAutoTickMsg](msgs) != 1 {
		t.Errorf("zweiter Tick: %v, erwartet nur ein neuer Zeitgeber", msgs)
	}
	if m.fm.panels[0].auto.readSeq != seq || left.reads.Load() != reads {
		t.Error("zweiter Tick hat ein zweites Einlesen gestartet")
	}
}

// TestFMAutoNoConfigWrite - Das automatische Einlesen schreibt nichts in die
// Konfiguration (rememberFMPath entfällt): ein gemerkter anderer Pfad bleibt,
// die Datei ist danach byte-gleich. Gegenprobe zum manuellen Einlesen, das
// den Pfad weiterhin merkt.
func TestFMAutoNoConfigWrite(t *testing.T) {
	m, left, _ := b93Model(t)
	key := fmLastPathKey("id-0")
	if err := updateConfig(m.configPath, func(cfg *AppConfig) bool {
		cfg.FileManagerLastPaths = map[string]string{key: "/elsewhere"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = b93Arm(t, m)
	b93Add(left.memFS, "neu.txt")
	for i := 0; i < 3; i++ {
		m, _ = b93Cycle(t, m, 0)
	}
	after, _ := os.ReadFile(m.configPath)
	if string(after) != string(before) {
		t.Errorf("Konfiguration beim Auto-Einlesen verändert:\n%s\n---\n%s", before, after)
	}
	// Gegenprobe: Strg+R merkt den Pfad wieder
	m = pressRun(t, m, "ctrl+r")
	cfg, _ := LoadConfig(m.configPath)
	if cfg.FileManagerLastPaths[key] != "/home/a" {
		t.Errorf("Strg+R merkt den Pfad nicht mehr: %q", cfg.FileManagerLastPaths[key])
	}
}

// TestFMAutoKeysStayUsableDuringRead - Während ein Auto-Einlesen läuft, bleibt
// die Bedienung frei: Enter wechselt das Verzeichnis. Das veraltete Ergebnis
// (andere Lesenummer, anderer Pfad) darf weder das neue Verzeichnis noch die
// Liste überschreiben.
func TestFMAutoKeysStayUsableDuringRead(t *testing.T) {
	m, _, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, ok := b93Pick[fmAutoReadMsg](msgs)
	if !ok {
		t.Fatalf("kein Einlesen: %v", msgs)
	}
	m = cursorTo(t, m, "projekt")
	updated, cmd := m.Update(fmKey("enter"))
	m = updated.(AppModel)
	if cmd == nil || !m.fm.panels[0].loading {
		t.Fatal("Enter während des Auto-Einlesens wirkungslos")
	}
	// Altes Ergebnis kommt, während der Wechsel noch läuft
	m, _ = b93Send(t, m, read)
	if m.fm.panels[0].path != "/home/a" || !m.fm.panels[0].loading {
		t.Errorf("veraltetes Ergebnis verändert das Fenster: Pfad %q, loading %v", m.fm.panels[0].path, m.fm.panels[0].loading)
	}
	m = runCmd(t, m, cmd)
	if m.fm.panels[0].path != "/home/a/projekt" || b93LeftNames(m) != "..,main.go" {
		t.Fatalf("Wechsel nicht übernommen: %q %s", m.fm.panels[0].path, b93LeftNames(m))
	}
	// Das alte Ergebnis noch einmal (andere Nummer, anderer Pfad): wirkungslos
	m, _ = b93Send(t, m, read)
	if m.fm.panels[0].path != "/home/a/projekt" || b93LeftNames(m) != "..,main.go" {
		t.Errorf("spätes altes Ergebnis überschreibt: %q %s", m.fm.panels[0].path, b93LeftNames(m))
	}
}

// TestFMAutoStaleReadResults - Ergebnisse mit veralteter Lesenummer oder
// anderem Pfad werden verworfen (Liste, Cursor, Markierungen unverändert);
// eine veraltete Generation setzt nur die Kette nicht fort.
func TestFMAutoStaleReadResults(t *testing.T) {
	m, _, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, _ := b93Pick[fmAutoReadMsg](msgs)
	fake := []fmEntry{b93Up(), b93File("fremd.txt")}
	before := b93LeftNames(m)
	seq, gen := read.seq, read.gen

	cases := map[string]fmAutoReadMsg{
		"alte Lesenummer": {session: read.session, side: 0, gen: gen, seq: seq - 1, path: "/home/a", entries: fake},
		"neue Lesenummer": {session: read.session, side: 0, gen: gen, seq: seq + 1, path: "/home/a", entries: fake},
		"anderer Pfad":    {session: read.session, side: 0, gen: gen, seq: seq, path: "/home", entries: fake},
		"andere Sitzung":  {session: read.session + 1, side: 0, gen: gen, seq: seq, path: "/home/a", entries: fake},
		"falsche Seite":   {session: read.session, side: 1, gen: gen, seq: seq, path: "/home/a", entries: fake},
		"Seite -1":        {session: read.session, side: -1, gen: gen, seq: seq, path: "/home/a", entries: fake},
		"Seite 7":         {session: read.session, side: 7, gen: gen, seq: seq, path: "/home/a", entries: fake},
	}
	for label, msg := range cases {
		next, out := b93Send(t, m, msg)
		if b93LeftNames(next) != before {
			t.Errorf("%s: Liste verändert: %s", label, b93LeftNames(next))
		}
		if b93Count[fmAutoReadMsg](out) != 0 {
			t.Errorf("%s: löst ein neues Einlesen aus", label)
		}
	}
	// Veraltete Generation: Ergebnis gilt (richtige Nummer), Kette endet aber
	stale := fmAutoReadMsg{session: read.session, side: 0, gen: gen - 1, seq: seq, path: "/home/a", entries: m.fm.panels[0].all}
	if _, out := b93Send(t, m, stale); b93Count[fmAutoTickMsg](out) != 0 {
		t.Error("veraltete Generation plant einen neuen Zeitgeber")
	}
}

// TestFMAutoStaleTick - Zeitgeber mit alter Generation, falscher Seite oder
// falscher Sitzung tun nichts (kein Lesen, kein neuer Zeitgeber).
func TestFMAutoStaleTick(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	reads := left.reads.Load()
	cur := b93TickOf(m, 0)
	for label, tick := range map[string]fmAutoTickMsg{
		"alte Generation": {session: cur.session, side: 0, gen: cur.gen - 1},
		"neue Generation": {session: cur.session, side: 0, gen: cur.gen + 1},
		"andere Sitzung":  {session: cur.session - 1, side: 0, gen: cur.gen},
		"Seite -1":        {session: cur.session, side: -1, gen: cur.gen},
		"Seite 2":         {session: cur.session, side: 2, gen: cur.gen},
	} {
		if _, out := b93Send(t, m, tick); len(out) != 0 {
			t.Errorf("%s: %v", label, out)
		}
	}
	if left.reads.Load() != reads {
		t.Error("veralteter Zeitgeber hat gelesen")
	}
}

// --- Pause ---

// b93AssertPaused prüft: Der Tick liest nicht, plant sich nur neu (genau ein
// Zeitgeber derselben Generation) und verändert die Liste nicht.
func b93AssertPaused(t *testing.T, label string, m AppModel, left *b93AutoFS) {
	t.Helper()
	reads := left.reads.Load()
	names := b93LeftNames(m)
	next, msgs := b93Send(t, m, b93TickOf(m, 0))
	if b93Count[fmAutoReadMsg](msgs) != 0 || left.reads.Load() != reads {
		t.Errorf("%s: Tick liest trotz Pause", label)
	}
	if b93Count[fmAutoTickMsg](msgs) != 1 {
		t.Errorf("%s: Tick plant sich nicht neu: %v", label, msgs)
	}
	if b93LeftNames(next) != names || next.fm.panels[0].auto.autoSeq != 0 {
		t.Errorf("%s: Zustand während der Pause verändert", label)
	}
}

// TestFMAutoPausedWhileBusy - Pause bei jedem Dialog, geöffnetem Menü,
// Betrachter, Editor, laufendem Einlesen von Hand und fremder Ansicht; nach
// dem Schließen liest der nächste Tick wieder.
func TestFMAutoPausedWhileBusy(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)

	for dialog := fmDialogCopyConfirm; dialog <= fmDialogUnselectGroup; dialog++ {
		d := m
		d.fm.dialog = dialog
		b93AssertPaused(t, fmt.Sprintf("Dialog %d", dialog), d, left)
	}
	v := m
	v.fm.viewing = true
	b93AssertPaused(t, "Betrachter", v, left)
	e := m
	e.fm.editing = true
	b93AssertPaused(t, "Editor", e, left)
	l := m
	l.fm.panels[0].loading = true
	b93AssertPaused(t, "Einlesen von Hand", l, left)
	s := m
	s.state = ViewList
	b93AssertPaused(t, "andere Ansicht", s, left)

	// Echte Abläufe: Menü, F5 (Kopieren), F8 (Löschen), F7 (Verzeichnis), F3
	mm := pressRun(t, m, "f9")
	b93AssertPaused(t, "Menü", mm, left)
	mm = pressRun(t, m, "end")
	for _, key := range []string{"f5", "f8", "f7"} {
		d := pressRun(t, mm, key)
		if d.fm.dialog == fmDialogNone {
			t.Fatalf("%s öffnet keinen Dialog", key)
		}
		b93AssertPaused(t, "Taste "+key, d, left)
		// Dialog schließen: der nächste Tick liest wieder
		d = pressRun(t, d, "esc")
		if d.fm.dialog != fmDialogNone {
			t.Fatalf("%s: Dialog nach Esc noch offen", key)
		}
		if _, msgs := b93Send(t, d, b93TickOf(d, 0)); b93Count[fmAutoReadMsg](msgs) != 1 {
			t.Errorf("%s: nach dem Schließen wird nicht gelesen: %v", key, msgs)
		}
	}
	mm = pressRun(t, m, "end")
	mm = pressRun(t, mm, "f3")
	if !mm.fm.viewing {
		t.Fatal("F3 öffnet keinen Betrachter")
	}
	b93AssertPaused(t, "Betrachter (F3)", mm, left)
}

// TestFMAutoResultDiscardedDuringPause - Kommt das Ergebnis erst, nachdem ein
// Dialog aufging, wird es verworfen (der Nutzer sieht keine springende
// Liste unter dem Dialog); die Kette läuft weiter.
func TestFMAutoResultDiscardedDuringPause(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, _ := b93Pick[fmAutoReadMsg](msgs)
	b93Add(left.memFS, "neu.txt")
	// Das Ergebnis enthält die neue Datei (frisch gelesen nach dem Anlegen)
	read, _ = b93Pick[fmAutoReadMsg](b93Msgs(t, m.fmAutoReadCmd(read.side, read.gen, read.seq)))
	if !strings.Contains(strings.Join(b93Names(read.entries), ","), "neu.txt") {
		t.Fatalf("Ausgangslage: neue Datei fehlt im Ergebnis: %v", b93Names(read.entries))
	}
	m = press(t, m, "f7")
	if m.fm.dialog != fmDialogMkdir {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	before := b93LeftNames(m)
	m, out := b93Send(t, m, read)
	if b93LeftNames(m) != before {
		t.Errorf("Liste während des Dialogs verändert: %s", b93LeftNames(m))
	}
	if b93Count[fmAutoTickMsg](out) != 1 {
		t.Errorf("Kette bricht ab: %v", out)
	}
	if m.fm.panels[0].auto.autoSeq != 0 {
		t.Error("autoSeq bleibt hängen - nie wieder ein Einlesen")
	}
}

// --- Verbindungsabriss und Fehler ---

// TestFMAutoConnectionLostNoReconnect - Abriss: KEIN Neuverbinden (fmConnect
// wird nicht gerufen), KEIN Passwortdialog; einmal "Verbindung unterbrochen",
// danach ruht das Fenster (kein Lesen, keine zweite Meldung), die Kette
// läuft weiter. Strg+R verbindet wie bisher neu, schaltet das automatische
// Einlesen wieder ein, danach liest der Tick wieder.
func TestFMAutoConnectionLostNoReconnect(t *testing.T) {
	left := &b93AutoFS{memFS: b93Tree()}
	fresh := &b93AutoFS{memFS: b93Tree()}
	b93Add(fresh.memFS, "nach-reconnect.txt")
	conn := &b93Connector{left: left, right: &b93AutoFS{memFS: newMemFS("/srv/b")}, reLeft: fresh}
	m := b93OpenConn(t, conn)
	m, _ = b93Arm(t, m)
	base := conn.calls.Load()
	left.lost.Store(true)
	reads := left.reads.Load()

	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, ok := b93Pick[fmAutoReadMsg](msgs)
	if !ok || !read.lost || !errors.Is(read.err, errConnectionLost) {
		t.Fatalf("Ergebnis = %+v (%v)", read, ok)
	}
	if left.reads.Load() != reads {
		t.Error("bekannt verlorene Verbindung wird trotzdem gelesen")
	}
	m, msgs = b93Send(t, m, read)
	want := fmt.Sprintf(m.tr(txtFMAutoConnLost), sanitizeFileName(m.fm.panels[0].conn.Name))
	if m.fm.message != want {
		t.Errorf("Meldung = %q, erwartet %q", m.fm.message, want)
	}
	if conn.calls.Load() != base || m.fm.dialog != fmDialogNone || m.fm.panels[0].fs != remoteFS(left) {
		t.Errorf("Neuverbinden/Dialog: Aufrufe %d->%d, Dialog %v", base, conn.calls.Load(), m.fm.dialog)
	}
	if !m.fm.panels[0].auto.off || b93Count[fmAutoTickMsg](msgs) != 1 {
		t.Errorf("Fenster nicht in Ruhe (off=%v) oder Kette abgebrochen: %v", m.fm.panels[0].auto.off, msgs)
	}
	// Zweiter Tick: kein Lesen, keine zweite Meldung
	m.fm.message = ""
	m, msgs = b93Send(t, m, b93TickOf(m, 0))
	if b93Count[fmAutoReadMsg](msgs) != 0 || m.fm.message != "" || left.reads.Load() != reads {
		t.Errorf("zweiter Tick: %v, Meldung %q", msgs, m.fm.message)
	}
	// Strg+R verbindet neu und schaltet wieder ein
	m = pressRun(t, m, "ctrl+r")
	if conn.calls.Load() != base+1 {
		t.Fatalf("Strg+R: %d Verbindungsversuche, erwartet 1", conn.calls.Load()-base)
	}
	if m.fm.panels[0].auto.off || m.fm.panels[0].fs != remoteFS(fresh) {
		t.Errorf("nach Strg+R: off=%v, neues Dateisystem %v", m.fm.panels[0].auto.off, m.fm.panels[0].fs == remoteFS(fresh))
	}
	m, _ = b93Cycle(t, m, 0)
	if !strings.Contains(b93LeftNames(m), "nach-reconnect.txt") {
		t.Errorf("nach dem Neuverbinden wird wieder gelesen: %s", b93LeftNames(m))
	}
}

// TestFMAutoLostDuringRead - Reißt die Verbindung während des Lesens ab (der
// Fehler kommt vom Lesen selbst), gilt dasselbe: lost, keine Verbindung,
// kein Dialog.
func TestFMAutoLostDuringRead(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, _ := b93Pick[fmAutoReadMsg](msgs)
	left.lost.Store(true)
	read.err, read.lost, read.entries = errConnectionLost, true, nil
	m, _ = b93Send(t, m, read)
	if !m.fm.panels[0].auto.off || m.fm.dialog != fmDialogNone || !strings.Contains(m.fm.message, sanitizeFileName(m.fm.panels[0].conn.Name)) {
		t.Errorf("off=%v, Dialog %v, Meldung %q", m.fm.panels[0].auto.off, m.fm.dialog, m.fm.message)
	}
	if b93LeftNames(m) == "" {
		t.Error("alte Liste verloren")
	}
}

// TestFMAutoReadErrorOnce - Anderer Lesefehler (z. B. Rechte): einmal eine
// Meldung, die alte Liste und der Pfad bleiben (kein Verzeichniswechsel); ein
// zweiter Fehler meldet nichts mehr; nach einem Erfolg wird wieder gemeldet.
func TestFMAutoReadErrorOnce(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	before := b93LeftNames(m)
	left.setErr(os.ErrPermission)
	m, _ = b93Cycle(t, m, 0)
	if m.fm.message == "" || !strings.Contains(m.fm.message, "/home/a") {
		t.Errorf("Meldung = %q", m.fm.message)
	}
	if b93LeftNames(m) != before || m.fm.panels[0].path != "/home/a" {
		t.Errorf("Liste/Pfad verändert: %q %s", m.fm.panels[0].path, b93LeftNames(m))
	}
	m.fm.message = ""
	m, _ = b93Cycle(t, m, 0)
	if m.fm.message != "" {
		t.Errorf("zweiter Fehler meldet erneut: %q", m.fm.message)
	}
	left.setErr(nil)
	m, _ = b93Cycle(t, m, 0)
	left.setErr(os.ErrPermission)
	m, _ = b93Cycle(t, m, 0)
	if m.fm.message == "" {
		t.Error("nach einem Erfolg wird ein neuer Fehler nicht gemeldet")
	}
	if m.fm.panels[0].auto.off {
		t.Error("ein Lesefehler (kein Abriss) schaltet das Fenster ab")
	}
}

// TestFMAutoSlowDirectoryTurnsOff - Dauert das Lesen länger als 15 s, ist das
// automatische Einlesen für dieses Verzeichnis aus (kein Tick liest mehr)
// bis zum nächsten Einlesen von Hand; dauert auch das zu lange, bleibt es
// aus. Die Lesedauer wird für das Intervall gemerkt.
func TestFMAutoSlowDirectoryTurnsOff(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	m, msgs := b93Send(t, m, b93TickOf(m, 0))
	read, _ := b93Pick[fmAutoReadMsg](msgs)
	read.elapsed = fmAutoMaxRead + time.Second
	m, out := b93Send(t, m, read)
	if !m.fm.panels[0].auto.off || m.fm.panels[0].auto.lastRead != read.elapsed {
		t.Errorf("off=%v, lastRead=%v", m.fm.panels[0].auto.off, m.fm.panels[0].auto.lastRead)
	}
	if b93Count[fmAutoTickMsg](out) != 1 {
		t.Errorf("Kette endet: %v", out)
	}
	reads := left.reads.Load()
	if _, out := b93Send(t, m, b93TickOf(m, 0)); b93Count[fmAutoReadMsg](out) != 0 || left.reads.Load() != reads {
		t.Error("langsames Verzeichnis wird trotzdem automatisch gelesen")
	}
	// Von Hand eingelesen (schnell): wieder an
	m = pressRun(t, m, "ctrl+r")
	if m.fm.panels[0].auto.off {
		t.Error("Einlesen von Hand schaltet nicht wieder ein")
	}
	// Von Hand eingelesen, aber auch langsam: bleibt aus
	p := &m.fm.panels[0]
	p.noteManualRead(fmAutoMaxRead + time.Millisecond)
	if !p.auto.off {
		t.Error("langsames Einlesen von Hand schaltet ein")
	}
	p.noteManualRead(fmAutoMaxRead)
	if p.auto.off {
		t.Error("genau 15 s gilt noch als schnell genug")
	}
}

// --- Cursorregel im Ablauf ---

// b93BigModel öffnet ein Verzeichnis mit 60 Dateien f00 bis f59 (links).
func b93BigModel(t *testing.T) (AppModel, *b93AutoFS) {
	t.Helper()
	left := &b93AutoFS{memFS: newMemFS("/home/a")}
	for i := 0; i < 60; i++ {
		left.addFile(fmt.Sprintf("/home/a/f%02d", i), "x", 0o644, copyTestTime)
	}
	conn := &b93Connector{left: left, right: &b93AutoFS{memFS: newMemFS("/srv/b")}}
	return b93OpenConn(t, conn), left
}

// TestFMAutoKeepsCursorNameAndRow - Nutzerwunsch: Cursor weiter auf derselben
// Datei und in derselben Bildschirmzeile, wenn davor Dateien dazukommen bzw.
// wegfallen.
func TestFMAutoKeepsCursorNameAndRow(t *testing.T) {
	m, left := b93BigModel(t)
	m, _ = b93Arm(t, m)
	rows := m.fmVisibleRows()
	p := &m.fm.panels[0]
	row := b93CursorOn(t, p, "f30", 20, rows)
	if row < 0 || row >= rows {
		t.Fatalf("Ausgangslage unsinnig: Zeile %d von %d", row, rows)
	}
	for _, step := range []struct {
		label string
		do    func()
	}{
		{"3 davor dazu", func() {
			for _, n := range []string{"a1", "a2", "a3"} {
				b93Add(left.memFS, n)
			}
		}},
		{"2 davor weg", func() { b93Del(left.memFS, "a1"); b93Del(left.memFS, "f00") }},
		{"danach dazu", func() { b93Add(left.memFS, "zz1"); b93Add(left.memFS, "zz2") }},
	} {
		step.do()
		m, _ = b93Cycle(t, m, 0)
		p = &m.fm.panels[0]
		if got := b93CursorName(p); got != "f30" {
			t.Fatalf("%s: Cursor auf %q, erwartet f30", step.label, got)
		}
		if p.cursor-p.offset != row {
			t.Errorf("%s: Bildschirmzeile %d, erwartet %d", step.label, p.cursor-p.offset, row)
		}
	}
}

// TestFMAutoCursorNameGoneTakesNext - Die Datei unter dem Cursor verschwindet:
// der Cursor geht auf die nächste in der Sortierung; sind alle Folgenden auch
// weg, auf die letzte; die Liste wird kürzer als der Versatz: Versatz geklemmt.
func TestFMAutoCursorNameGoneTakesNext(t *testing.T) {
	m, left := b93BigModel(t)
	m, _ = b93Arm(t, m)
	rows := m.fmVisibleRows()
	p := &m.fm.panels[0]
	b93CursorOn(t, p, "f30", 25, rows)
	b93Del(left.memFS, "f30")
	m, _ = b93Cycle(t, m, 0)
	if got := b93CursorName(&m.fm.panels[0]); got != "f31" {
		t.Errorf("Cursor auf %q, erwartet f31", got)
	}
	for i := 31; i < 60; i++ {
		b93Del(left.memFS, fmt.Sprintf("f%02d", i))
	}
	m, _ = b93Cycle(t, m, 0)
	p = &m.fm.panels[0]
	if got := b93CursorName(p); got != "f29" || p.cursor != len(p.entries)-1 {
		t.Errorf("Cursor auf %q (%d von %d), erwartet f29 als letzter", got, p.cursor, len(p.entries))
	}
	if p.offset > max(len(p.entries)-rows, 0) || p.cursor-p.offset >= rows || p.offset < 0 {
		t.Errorf("Versatz %d bei %d Einträgen, %d Zeilen", p.offset, len(p.entries), rows)
	}
	// Fast alles gelöscht: nur "..", Cursor und Versatz 0
	for i := 0; i < 30; i++ {
		b93Del(left.memFS, fmt.Sprintf("f%02d", i))
	}
	m, _ = b93Cycle(t, m, 0)
	p = &m.fm.panels[0]
	if len(p.entries) != 1 || p.cursor != 0 || p.offset != 0 {
		t.Errorf("leeres Verzeichnis: %d Einträge, Cursor %d, Versatz %d", len(p.entries), p.cursor, p.offset)
	}
}

// TestFMAutoCursorOnParentStays - Cursor auf ".." bleibt dort.
func TestFMAutoCursorOnParentStays(t *testing.T) {
	m, left := b93BigModel(t)
	m, _ = b93Arm(t, m)
	m = cursorTo(t, m, "..")
	b93Add(left.memFS, "a0")
	m, _ = b93Cycle(t, m, 0)
	p := &m.fm.panels[0]
	if p.cursor != 0 || p.offset != 0 {
		t.Errorf("Cursor/Versatz %d/%d, erwartet 0/0", p.cursor, p.offset)
	}
}

// TestFMAutoUnchangedListKeepsEverything - unveränderte Liste: Cursor,
// Versatz und Markierungen bleiben genau gleich.
func TestFMAutoUnchangedListKeepsEverything(t *testing.T) {
	m, _ := b93BigModel(t)
	m, _ = b93Arm(t, m)
	p := &m.fm.panels[0]
	p.cursor, p.offset = 40, 25
	p.entries[5].marked, p.entries[44].marked = true, true
	marks := strings.Join(markedNames(*p), ",")
	m, _ = b93Cycle(t, m, 0)
	p = &m.fm.panels[0]
	if p.cursor != 40 || p.offset != 25 || strings.Join(markedNames(*p), ",") != marks {
		t.Errorf("Cursor/Versatz %d/%d, markiert %v (vorher %s)", p.cursor, p.offset, markedNames(*p), marks)
	}
}

// TestFMRescanKeepsCursorRule - Strg+R folgt derselben Cursorregel: der
// Zustand BEI ANKUNFT des Ergebnisses zählt. Der Cursor wandert nach dem
// Auslösen der Taste noch weiter: das Ergebnis richtet sich nach dem neuen
// Cursor, nicht nach dem beim Tastendruck.
func TestFMRescanKeepsCursorRule(t *testing.T) {
	m, left := b93BigModel(t)
	rows := m.fmVisibleRows()
	p := &m.fm.panels[0]
	row := b93CursorOn(t, p, "f30", 22, rows)
	b93Add(left.memFS, "a1")
	b93Add(left.memFS, "a2")
	updated, cmd := m.Update(fmKey("ctrl+r"))
	m = updated.(AppModel)
	if cmd == nil {
		t.Fatal("Strg+R startet kein Einlesen")
	}
	// Während das Einlesen läuft, geht der Cursor eine Zeile weiter
	m.fm.panels[0].cursor++
	m = runCmd(t, m, cmd)
	p = &m.fm.panels[0]
	if got := b93CursorName(p); got != "f31" {
		t.Errorf("Cursor auf %q, erwartet f31 (Zustand bei Ankunft)", got)
	}
	if p.cursor-p.offset != row+1 {
		t.Errorf("Bildschirmzeile %d, erwartet %d", p.cursor-p.offset, row+1)
	}
	if p.loading {
		t.Error("Fenster noch im Zustand 'lädt'")
	}
	// Name fehlt bei Ankunft: nächster
	b93Del(left.memFS, "f31")
	m = pressRun(t, m, "ctrl+r")
	if got := b93CursorName(&m.fm.panels[0]); got != "f32" {
		t.Errorf("fehlender Name: Cursor auf %q, erwartet f32", got)
	}
}

// TestFMAutoMarksFollowNameAndKind - Markierungen bleiben bei Name + Art;
// wird aus der markierten Datei "x" ein Verzeichnis "x", ist die Markierung
// weg (SICHERHEIT: F8 träfe sonst ein Verzeichnis, das nie markiert wurde);
// weggefallene Einträge zählen nicht mehr.
func TestFMAutoMarksFollowNameAndKind(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	for _, name := range []string{"a.jpg", "b.txt", "notiz.txt", "zeta.txt"} {
		m = cursorTo(t, m, name)
		m = b93Press(t, m, "insert")
	}
	if len(markedNames(m.fm.panels[0])) != 4 {
		t.Fatalf("Ausgangslage: %v", markedNames(m.fm.panels[0]))
	}
	b93Del(left.memFS, "b.txt")
	b93Del(left.memFS, "notiz.txt")
	b93AddDir(left.memFS, "notiz.txt")
	m, _ = b93Cycle(t, m, 0)
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "a.jpg,zeta.txt" {
		t.Errorf("markiert = %s, erwartet a.jpg,zeta.txt", got)
	}
	if n, _ := m.fm.panels[0].markedSummary(); n != 2 {
		t.Errorf("markedSummary = %d, erwartet 2", n)
	}
	// F8 sieht nur die zwei markierten Dateien
	m = pressRun(t, m, "f8")
	if m.fm.dialog != fmDialogDeleteConfirm {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	if text := stripANSI(m.View()); !strings.Contains(text, "2 Einträge löschen?") {
		t.Errorf("Löschdialog zählt nicht genau die 2 markierten Dateien:\n%s", text)
	}
}

// TestFMAutoAppliesFilter - Der Filter gilt auch für automatisch gelesene
// Listen: neue passende Datei sichtbar, neue andere unsichtbar, all hält alles.
func TestFMAutoAppliesFilter(t *testing.T) {
	m, left, _ := b93Model(t)
	m, _ = b93Arm(t, m)
	pat, _ := compileFMPattern("*.jpg")
	m.fm.panels[0].setFilter("*.jpg", pat, m.fmVisibleRows())
	b93Add(left.memFS, "neu.jpg")
	b93Add(left.memFS, "neu.txt")
	m, _ = b93Cycle(t, m, 0)
	if got := b93LeftNames(m); got != "..,projekt,a.jpg,neu.jpg" {
		t.Errorf("sichtbar = %s", got)
	}
	if v, a := m.fm.panels[0].filterCounts(); v != 3 || a != 7 {
		t.Errorf("filterCounts = %d/%d, erwartet 3/7", v, a)
	}
}

// --- Platzabfrage ---

// b93SpaceModel öffnet den Datei-Manager mit b93SpaceFS links.
func b93SpaceModel(t *testing.T) (AppModel, *b93SpaceFS) {
	t.Helper()
	left := &b93SpaceFS{b93AutoFS: &b93AutoFS{memFS: b93Tree()}}
	left.setSpace(fmSpace{free: 5 << 30, total: 10 << 30, percent: 50}, true)
	right := &b93AutoFS{memFS: newMemFS("/srv/b")}
	return b93OpenConn(t, &b93Connector{left: left, right: right}), left
}

// TestFMSpaceQueryFlow - fmSpaceCmd: genau eine Abfrage je Fenster (busy),
// das Ergebnis erscheint im Fenster; ohne spaceReporter (memFS) keine Abfrage.
func TestFMSpaceQueryFlow(t *testing.T) {
	m, left := b93SpaceModel(t)
	calls := left.calls.Load()
	cmd := m.fmSpaceCmd(0)
	if cmd == nil || !m.fm.panels[0].space.busy {
		t.Fatal("keine Abfrage gestartet")
	}
	if again := m.fmSpaceCmd(0); again != nil {
		t.Error("zweite Abfrage, obwohl eine läuft")
	}
	if m.fmSpaceCmd(1) != nil {
		t.Error("memFS (kein spaceReporter) wird abgefragt")
	}
	msg, ok := b93Pick[fmSpaceMsg](b93Msgs(t, cmd))
	if !ok || !msg.ok || msg.path != "/home/a" || left.calls.Load() != calls+1 {
		t.Fatalf("Ergebnis %+v (%v), Aufrufe %d (vorher %d)", msg, ok, left.calls.Load(), calls)
	}
	m, _ = b93Send(t, m, msg)
	s := m.fm.panels[0].space
	if !s.ok || s.busy || s.path != "/home/a" || s.value.percent != 50 {
		t.Errorf("space = %+v", s)
	}
	// Wieder frei: die nächste Abfrage startet
	if m.fmSpaceCmd(0) == nil {
		t.Error("nach dem Ergebnis keine neue Abfrage möglich")
	}
}

// TestFMSpaceStaleResults - veraltete Ergebnisse: andere Sitzung wirkungslos;
// andere Nummer wirkungslos (busy bleibt); anderer Pfad verworfen und für den
// aktuellen Pfad neu gefragt.
func TestFMSpaceStaleResults(t *testing.T) {
	m, left := b93SpaceModel(t)
	cmd := m.fmSpaceCmd(0)
	msg, _ := b93Pick[fmSpaceMsg](b93Msgs(t, cmd))
	seq := m.fm.panels[0].space.seq

	if next, out := b93Send(t, m, fmSpaceMsg{session: msg.session + 1, side: 0, seq: seq, path: "/home/a", space: msg.space, ok: true}); len(out) != 0 || next.fm.panels[0].space.ok {
		t.Error("Ergebnis der falschen Sitzung angenommen")
	}
	if next, out := b93Send(t, m, fmSpaceMsg{session: msg.session, side: 0, seq: seq - 1, path: "/home/a", space: msg.space, ok: true}); len(out) != 0 || next.fm.panels[0].space.ok || !next.fm.panels[0].space.busy {
		t.Error("Ergebnis mit alter Nummer angenommen")
	}
	for _, side := range []int{-1, 2, 9} {
		if _, out := b93Send(t, m, fmSpaceMsg{session: msg.session, side: side, seq: seq, ok: true}); len(out) != 0 {
			t.Errorf("Seite %d: %v", side, out)
		}
	}
	// Anderer Pfad: verworfen, neu gefragt
	other := msg
	other.path = "/home"
	calls := left.calls.Load()
	next, out := b93Send(t, m, other)
	if next.fm.panels[0].space.ok {
		t.Error("Ergebnis für anderen Pfad angezeigt")
	}
	if got, ok := b93Pick[fmSpaceMsg](out); !ok || got.path != "/home/a" || got.seq != seq+1 || left.calls.Load() != calls+1 {
		t.Errorf("keine neue Abfrage für den aktuellen Pfad: %+v (%v)", got, ok)
	}
}

// TestFMSpaceUnplausibleOnlyHidesOnce - ok=false (unplausible Werte) blendet
// die Anzeige nur aus: die nächste Abfrage fragt wieder (nur ein Anfragefehler
// im sftpFS schaltet für die Verbindung ab, siehe filemanager_space_test.go).
func TestFMSpaceUnplausibleOnlyHidesOnce(t *testing.T) {
	m, left := b93SpaceModel(t)
	left.setSpace(fmSpace{}, false)
	m, _ = b93Arm(t, m)
	m, out := b93Cycle(t, m, 0)
	space, ok := b93Pick[fmSpaceMsg](out)
	if !ok {
		t.Fatalf("Auto-Einlesen fragt den Platz nicht: %v", out)
	}
	m, _ = b93Send(t, m, space)
	if m.fm.panels[0].space.ok {
		t.Error("Anzeige trotz ok=false")
	}
	left.setSpace(fmSpace{free: 1 << 30, total: 2 << 30, percent: 50}, true)
	m, out = b93Cycle(t, m, 0)
	space, ok = b93Pick[fmSpaceMsg](out)
	if !ok {
		t.Fatal("nach ok=false wird nie wieder gefragt")
	}
	m, _ = b93Send(t, m, space)
	if !m.fm.panels[0].space.ok || m.fm.panels[0].space.value.percent != 50 {
		t.Errorf("space = %+v", m.fm.panels[0].space)
	}
}

// TestFMSpaceAfterManualRead - Einlesen von Hand fragt den Platz mit ab;
// ein Verzeichniswechsel löscht den Wert des alten Pfads sofort (kein Platz
// des falschen Verzeichnisses neben dem neuen Pfad).
func TestFMSpaceAfterManualRead(t *testing.T) {
	m, _ := b93SpaceModel(t)
	updated, cmd := m.Update(fmKey("ctrl+r"))
	m = updated.(AppModel)
	m = runCmd(t, m, cmd)
	if !m.fm.panels[0].space.busy {
		t.Error("Strg+R fragt den freien Platz nicht ab")
	}
	m.fm.panels[0].space.busy = false
	m.fm.panels[0].space.value, m.fm.panels[0].space.ok, m.fm.panels[0].space.path = fmSpace{free: 1, total: 2, percent: 50}, true, "/home/a"
	m = cursorTo(t, m, "projekt")
	m = pressRun(t, m, "enter")
	if m.fm.panels[0].path != "/home/a/projekt" {
		t.Fatalf("Pfad = %q", m.fm.panels[0].path)
	}
	if m.fm.panels[0].space.ok {
		t.Error("Platz des alten Verzeichnisses bleibt nach dem Wechsel stehen")
	}
	if !m.fm.panels[0].space.busy {
		t.Error("nach dem Wechsel wird nicht neu gefragt")
	}
}

// TestFMSpaceDriveList - Windows-Laufwerksliste "/": keine Abfrage, ein alter
// Wert wird gelöscht.
func TestFMSpaceDriveList(t *testing.T) {
	b93Fast(t)
	m := newListTestModel(t, "Rechts")
	m.fmConnect = func(conn Connection, password string) (remoteFS, error) { return newCopySource(), nil }
	drives := &driveListFS{localFS: &localFS{home: "/", windows: true}}
	m.fmLocalConnect = func() (remoteFS, error) { return drives, nil }
	m.termWidth, m.termHeight = 100, 30
	m = openPick(t, m)
	m = pickSide(t, m, m.tr(txtFMLocalPC))
	m = pickSide(t, m, "Rechts")
	if m.state != ViewFileManager || m.fm.panels[0].path != "/" {
		t.Fatalf("state %v, Pfad %q", m.state, m.fm.panels[0].path)
	}
	p := &m.fm.panels[0]
	p.space.busy = false
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 1, total: 2, percent: 50}, true, "/"
	if cmd := m.fmSpaceCmd(0); cmd != nil {
		t.Error("Abfrage in der Laufwerksliste")
	}
	if m.fm.panels[0].space.ok || m.fm.panels[0].space.busy {
		t.Errorf("Wert aus der Laufwerksliste bleibt: %+v", m.fm.panels[0].space)
	}
	// "+" und "-" wirken dort nicht
	for _, key := range []string{"+", "-"} {
		d := press(t, m, key)
		if d.fm.dialog != fmDialogNone || d.fm.message != d.tr(txtFMDriveList) {
			t.Errorf("%s in der Laufwerksliste: Dialog %v, Meldung %q", key, d.fm.dialog, d.fm.message)
		}
	}
	// Auto-Einlesen der Laufwerksliste klappt und fragt keinen Platz
	m, _ = b93Arm(t, m)
	m, out := b93Cycle(t, m, 0)
	if b93Count[fmSpaceMsg](out) != 0 {
		t.Errorf("Platzabfrage in der Laufwerksliste: %v", out)
	}
	if names := strings.Join(entryNames(m.fm.panels[0]), ","); names != "C:,D:" {
		t.Errorf("Laufwerksliste = %s", names)
	}
}

// TestFMSpaceClearedOnDirChange - applyListing löscht den Wert nur bei einem
// anderen Verzeichnis; beim Neuladen desselben bleibt er stehen (kein
// Flackern).
func TestFMSpaceClearedOnDirChange(t *testing.T) {
	p := b93Panel(b93Up(), b93File("a"))
	p.path = "/x"
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 1, total: 2, percent: 50}, true, "/x"
	p.applyListing("/x", p.all, "")
	if !p.space.ok {
		t.Error("Wert bei gleichem Verzeichnis gelöscht")
	}
	p.applyListing("/y", p.all, "")
	if p.space.ok || p.space.path != "" {
		t.Errorf("Wert beim Wechsel nach /y nicht gelöscht: %+v", p.space)
	}
}

// --- Schalter ---

// TestFMAutoRefreshSwitchPersisted - Menü Optionen: Schalter mit [x]/[ ],
// sofort gespeichert; Feld nur bei "aus" in der Datei (omitempty); der Schalter
// übersteht Schließen und erneutes Öffnen und gilt auch für neue Modelle.
func TestFMAutoRefreshSwitchPersisted(t *testing.T) {
	m, _, _ := b93Model(t)
	label := m.tr(txtFMMenuAutoRefresh)
	state := func(m AppModel) string {
		for _, item := range m.fmMenus()[2].items {
			if m.tr(item.label) == label {
				return item.key
			}
		}
		return "?"
	}
	if state(m) != "[x]" {
		t.Errorf("Standard: %q, erwartet [x]", state(m))
	}
	m = menuChoose(t, m, 2, label)
	if !m.fm.autoRefreshOff || state(m) != "[ ]" || m.fm.menuOpen {
		t.Fatalf("nach dem Ausschalten: off=%v, Anzeige %q, Menü offen %v", m.fm.autoRefreshOff, state(m), m.fm.menuOpen)
	}
	cfg, err := LoadConfig(m.configPath)
	if err != nil || !cfg.FileManagerAutoRefreshOff {
		t.Fatalf("nicht gespeichert: %v / %v", cfg, err)
	}
	raw, _ := os.ReadFile(m.configPath)
	if !strings.Contains(string(raw), `"file_manager_auto_refresh_off": true`) && !strings.Contains(string(raw), `"file_manager_auto_refresh_off":true`) {
		t.Errorf("Feld fehlt in der Datei:\n%s", raw)
	}
	// Schließen und neu öffnen: bleibt aus
	m = press(t, m, "f10")
	m = openPick(t, m)
	if !m.fm.autoRefreshOff {
		t.Error("Schalter nach erneutem Öffnen wieder an")
	}
	// Neues Modell aus derselben Konfiguration
	fresh := NewAppModel(m.configPath, "48", NewSSHManager(NewLogger()))
	if !fresh.fm.autoRefreshOff {
		t.Error("neues Modell liest den Schalter nicht")
	}
	// Wieder einschalten: Feld verschwindet (omitempty)
	m = press(t, m, "esc")
	m, _, _ = openMenuAfterReopen(t, m)
	m = menuChoose(t, m, 2, label)
	if m.fm.autoRefreshOff {
		t.Fatal("Schalter nicht wieder an")
	}
	raw, _ = os.ReadFile(m.configPath)
	if strings.Contains(string(raw), "file_manager_auto_refresh_off") {
		t.Errorf("Feld bei \"an\" noch in der Datei:\n%s", raw)
	}
}

// openMenuAfterReopen öffnet nach dem erneuten Öffnen der Auswahl wieder den
// Datei-Manager (Links/Rechts) mit memFS, damit das Menü bedienbar ist.
func openMenuAfterReopen(t *testing.T, m AppModel) (AppModel, *memFS, *memFS) {
	t.Helper()
	left, right := newCopySource(), newMemFS("/srv/b")
	m.fmConnect = func(conn Connection, password string) (remoteFS, error) {
		if conn.Name == "Links" {
			return left, nil
		}
		return right, nil
	}
	if m.state != ViewFMPick {
		m = openPick(t, m)
	}
	m = pickSide(t, m, "Links")
	m = pickSide(t, m, "Rechts")
	if m.state != ViewFileManager {
		t.Fatalf("state = %v (%q)", m.state, m.fm.message)
	}
	return m, left, right
}

// TestFMAutoRefreshConfigCompat - Alte connections.json ohne das Feld ergibt
// "an"; der Export enthält das Feld nie (auch bei "aus"); ein Import ändert
// den Schalter nicht.
func TestFMAutoRefreshConfigCompat(t *testing.T) {
	// Alte Datei ohne Feld
	m := newListTestModel(t, "A")
	raw, _ := os.ReadFile(m.configPath)
	if strings.Contains(string(raw), "file_manager_auto_refresh_off") {
		t.Fatalf("Standard schreibt das Feld:\n%s", raw)
	}
	cfg, err := LoadConfig(m.configPath)
	if err != nil || cfg.FileManagerAutoRefreshOff {
		t.Fatalf("alte Konfiguration: off=%v, %v", cfg.FileManagerAutoRefreshOff, err)
	}
	var probe AppModel
	probe.applyFMSettings(cfg)
	if probe.fm.autoRefreshOff {
		t.Error("alte Konfiguration ergibt \"aus\"")
	}
	cfg.FileManagerAutoRefreshOff = true
	probe.applyFMSettings(cfg)
	if !probe.fm.autoRefreshOff {
		t.Error("Feld true ergibt nicht \"aus\"")
	}

	// Export: nie das Feld
	if err := updateConfig(m.configPath, func(c *AppConfig) bool { c.FileManagerAutoRefreshOff = true; return true }); err != nil {
		t.Fatal(err)
	}
	cfg, _ = LoadConfig(m.configPath)
	exported := buildExportConfig(cfg.Connections, map[string]bool{cfg.Connections[0].ID: true})
	if exported.FileManagerAutoRefreshOff {
		t.Error("Export übernimmt den Schalter")
	}
	home := t.TempDir()
	file, err := writeExportFile("export.json", exported, home)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	if strings.Contains(string(data), "auto_refresh") {
		t.Errorf("Export enthält den Schalter:\n%s", data)
	}

	// Import ändert den Schalter nicht
	imported := []Connection{importConn("Neu", "neu.lan")}
	if _, err := applyImport(m.configPath, imported, map[string]bool{imported[0].ID: true}); err != nil {
		t.Fatal(err)
	}
	cfg, _ = LoadConfig(m.configPath)
	if !cfg.FileManagerAutoRefreshOff {
		t.Error("Import hat den Schalter zurückgesetzt")
	}
	if len(cfg.Connections) != 2 {
		t.Errorf("Import: %d Verbindungen, erwartet 2", len(cfg.Connections))
	}
}

// TestFMAutoRefreshSaveErrorStillSwitches - Scheitert das Speichern (die
// Konfiguration ist ein Verzeichnis), gilt der Schalter trotzdem für diese
// Sitzung und die Meldung nennt den Fehler (bereinigt).
func TestFMAutoRefreshSaveErrorStillSwitches(t *testing.T) {
	m, _, _ := b93Model(t)
	if err := os.Remove(m.configPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.configPath, 0o700); err != nil {
		t.Fatal(err)
	}
	updated, _ := m.fmToggleAutoRefresh()
	m = updated.(AppModel)
	if !m.fm.autoRefreshOff {
		t.Error("Schalter bleibt an trotz Speicherfehler")
	}
	if m.fm.message == "" || m.fm.message == m.tr(txtFMAutoRefreshOff) {
		t.Errorf("Meldung = %q, erwartet den Speicherfehler", m.fm.message)
	}
	if strings.ContainsAny(m.fm.message, "\x1b\x07") {
		t.Errorf("Steuerzeichen in der Meldung: %q", m.fm.message)
	}
}

// --- Routing ---

// TestFMAsyncMsgRouting - alle vier Nachrichtentypen laufen über
// AppModel.Update an den Datei-Manager (fmAsyncMsg-Fall in tui.go): jede
// bewirkt ihre Wirkung, keine geht verloren oder löst eine fremde Antwort aus.
func TestFMAsyncMsgRouting(t *testing.T) {
	m, left := b93SpaceModelWithRight(t)
	var _ fmAsyncMsg = fmAutoArmMsg{}
	var _ fmAsyncMsg = fmAutoTickMsg{}
	var _ fmAsyncMsg = fmAutoReadMsg{}
	var _ fmAsyncMsg = fmSpaceMsg{}
	m, out := b93Send(t, m, fmAutoArmMsg{session: m.fm.session})
	if b93Count[fmAutoTickMsg](out) != 2 {
		t.Fatalf("Arm: %v", out)
	}
	tick, _ := b93Pick[fmAutoTickMsg](out)
	m, out = b93Send(t, m, tick)
	read, ok := b93Pick[fmAutoReadMsg](out)
	if !ok {
		t.Fatalf("Tick: %v", out)
	}
	b93Add(left.memFS, "geroutet.txt")
	read.entries, read.err = nil, nil
	// Echtes Ergebnis erneut lesen (die Nachricht oben las vor dem Anlegen)
	cmd := m.fmAutoReadCmd(read.side, read.gen, read.seq)
	m.fm.panels[read.side].auto.readSeq = read.seq
	m.fm.panels[read.side].auto.autoSeq = read.seq
	read, _ = b93Pick[fmAutoReadMsg](b93Msgs(t, cmd))
	m, out = b93Send(t, m, read)
	if !strings.Contains(b93LeftNames(m), "geroutet.txt") {
		t.Errorf("Ergebnis nicht angewendet: %s", b93LeftNames(m))
	}
	space, ok := b93Pick[fmSpaceMsg](out)
	if !ok {
		t.Fatalf("Ergebnis fragt keinen Platz: %v", out)
	}
	m, _ = b93Send(t, m, space)
	if !m.fm.panels[0].space.ok {
		t.Error("fmSpaceMsg nicht angewendet")
	}
}

// b93SpaceModelWithRight ist b93SpaceModel mit dem linken b93SpaceFS und
// liefert das darunterliegende b93AutoFS (für Änderungen am Verzeichnis).
func b93SpaceModelWithRight(t *testing.T) (AppModel, *b93AutoFS) {
	t.Helper()
	m, left := b93SpaceModel(t)
	return m, left.b93AutoFS
}
