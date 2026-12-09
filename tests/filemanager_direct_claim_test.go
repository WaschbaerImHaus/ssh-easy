// Paket main - Tests: oberste Verzeichnisse des Direktwegs (Build 94,
// Sicherheitsfix 2026-12-08, Abschluss-Review Fund 1)
//
// Hintergrund: Der Direktweg (rsync auf dem Server) legte das oberste
// Zielverzeichnis erst nach der Prüfung "Ziel fehlt" an; wer im Zielordner
// schreiben durfte, konnte es vorher anlegen oder nach rsync austauschen und
// ein SFTP-setstat (folgt Symlinks) auf fremde Dateien lenken, oder die
// Gegenprobe mit einem eigenen Baum gleicher Größen täuschen (F6 löschte die
// Quelle). Der Fix: claimDirectTops legt jedes oberste Verzeichnis vor rsync
// selbst an (exklusiv, 0700, Besitzer merken), die Gegenprobe verwirft fremde
// Besitzer (directOwnerFilter), fixDirectAttrs und finishDirs prüfen das
// oberste Verzeichnis vorher frisch (directTopsForApply, finishDirectLevel),
// und bei Verbindungsverlust fragt fixDirectAttrs nicht mehr je Datei.
//
// Der Fake dcOwnFS ist ein memFS mit Besitzern (UID wie pkg/sftp in Sys())
// und verhält sich wie ein echter Server: chmod/Chtimes auf einen FREMDEN
// Eintrag - auch über einen Symlink - scheitert mit ErrPermission, auf einen
// eigenen (z. B. den Schlüssel des Opfers) gelingt es. Jeder Angriff wird im
// Fake mit einem Haken (Hook) an genau der Stelle des Ablaufs ausgelöst.
//
// Alle Fälle laufen für beide Formen des Direktwegs: Server 1 -> Server 2
// (directModeRemote) und gleiches Konto (directModeServer).
//
// @author Kurt Ingwer
// @date   2026-12-09 00:12
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

const (
	// dcMine - UID des Kontos, mit dem ssh-easy arbeitet (und des Opfers)
	dcMine uint32 = 1000
	// dcAttacker - UID eines Dritten mit Schreibrecht im Zielordner
	dcAttacker uint32 = 2000
)

// dcUIDInfo ergänzt eine Dateiinfo um die UID in Sys() (wie pkg/sftp).
type dcUIDInfo struct {
	os.FileInfo
	uid uint32
}

// Sys liefert *sftp.FileStat mit der UID, wie sie fileOwnerUID erwartet.
func (i dcUIDInfo) Sys() any { return &sftp.FileStat{UID: i.uid} }

// dcOwnFS ist ein memFS mit Besitzern und Haken für Angriffe. Es zeichnet
// alle verändernden Aufrufe auf (ops) und die Ziele von chmod/Chtimes nach
// Auflösen eines Symlinks (touched).
type dcOwnFS struct {
	*memFS
	mu     sync.Mutex
	owners map[string]uint32
	// createOwner - Besitzer, den ein per Mkdir angelegtes Verzeichnis bekommt
	createOwner map[string]uint32
	// mkdirMode - Rechte neu angelegter Verzeichnisse (Umask); 0 = memFS-Standard 0755
	mkdirMode fs.FileMode
	// afterLstat - nach der Lstat-Abfrage (die Antwort bleibt unverändert)
	afterLstat func(p string, err error)
	// afterReadDir - nach einer ReadDir-Abfrage
	afterReadDir func(p string)
	// beforeReadDir - vor ReadDir; ein Fehler ersetzt den Aufruf
	beforeReadDir func(p string) error
	// afterMkdir - nach einem gelungenen Mkdir (Umask schon angewendet)
	afterMkdir func(p string)
	// afterChmod - nach einem gelungenen chmod
	afterChmod func(p string)
	// chmodHook - vor jedem chmod (n zählt ab 1); skip=true: Erfolg melden,
	// aber nichts ändern; ein Fehler ersetzt den Aufruf
	chmodHook func(p string, n int) (skip bool, err error)
	lost      atomic.Bool
	// lostCalls - chmod/Chtimes-Aufrufe NACH dem Verbindungsverlust
	lostCalls atomic.Int32
	chmodN    atomic.Int32
	ops       []string
	touched   []string
}

// newDCOwnFS umhüllt m.
func newDCOwnFS(m *memFS) *dcOwnFS {
	return &dcOwnFS{memFS: m, owners: map[string]uint32{}, createOwner: map[string]uint32{}}
}

// record merkt einen Vorgang (threadsicher).
func (z *dcOwnFS) record(op string) {
	z.mu.Lock()
	z.ops = append(z.ops, op)
	z.mu.Unlock()
}

// opsWith liefert die aufgezeichneten Vorgänge, die mit prefix beginnen.
func (z *dcOwnFS) opsWith(prefix string) []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	var out []string
	for _, op := range z.ops {
		if strings.HasPrefix(op, prefix) {
			out = append(out, op)
		}
	}
	return out
}

// opsExact liefert die aufgezeichneten Vorgänge, die genau op lauten.
func (z *dcOwnFS) opsExact(op string) []string {
	var out []string
	for _, got := range z.opsWith(op) {
		if got == op {
			out = append(out, got)
		}
	}
	return out
}

// didTouch meldet, ob chmod/Chtimes je p selbst oder etwas darunter traf
// (nach Auflösen von Symlinks).
func (z *dcOwnFS) didTouch(p string) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	for _, t := range z.touched {
		if t == p || strings.HasPrefix(t, p+"/") {
			return true
		}
	}
	return false
}

// owner liefert die UID eines Pfades (Standard: dcMine).
func (z *dcOwnFS) owner(p string) uint32 {
	z.mu.Lock()
	defer z.mu.Unlock()
	if u, ok := z.owners[p]; ok {
		return u
	}
	return dcMine
}

// setOwner legt den Besitzer eines Pfades fest.
func (z *dcOwnFS) setOwner(p string, uid uint32) {
	z.mu.Lock()
	z.owners[p] = uid
	z.mu.Unlock()
}

// wrap hängt die UID an eine Dateiinfo.
func (z *dcOwnFS) wrap(p string, info os.FileInfo) os.FileInfo {
	return dcUIDInfo{FileInfo: info, uid: z.owner(p)}
}

// resolve löst einen Symlink eine Ebene auf (wie setstat auf einem Server).
func (z *dcOwnFS) resolve(p string) string {
	// Unter der Sperre des memFS lesen: Schreiber (Chmod, Chtimes, Hooks) ändern
	// die Knoten gleichzeitig
	z.memFS.mu.Lock()
	defer z.memFS.mu.Unlock()
	n := z.memFS.nodes[p]
	if n == nil || n.mode&fs.ModeSymlink == 0 {
		return p
	}
	if path.IsAbs(n.target) {
		return n.target
	}
	return path.Join(path.Dir(p), n.target)
}

// Lstat liefert die Angaben samt UID und ruft danach afterLstat.
func (z *dcOwnFS) Lstat(p string) (os.FileInfo, error) {
	info, err := z.memFS.Lstat(p)
	if z.afterLstat != nil {
		z.afterLstat(p, err)
	}
	if err != nil {
		return nil, err
	}
	return z.wrap(p, info), nil
}

// ReadDir liefert die Einträge samt UID.
func (z *dcOwnFS) ReadDir(p string) ([]os.FileInfo, error) {
	if z.beforeReadDir != nil {
		if err := z.beforeReadDir(p); err != nil {
			return nil, err
		}
	}
	infos, err := z.memFS.ReadDir(p)
	if err == nil {
		for i, info := range infos {
			infos[i] = z.wrap(path.Join(p, info.Name()), info)
		}
	}
	if z.afterReadDir != nil {
		z.afterReadDir(p)
	}
	return infos, err
}

// Mkdir legt ein Verzeichnis an (mit mkdirMode und createOwner) und zeichnet es auf.
func (z *dcOwnFS) Mkdir(p string) error {
	if err := z.memFS.Mkdir(p); err != nil {
		return err
	}
	z.record("mkdir " + p)
	if z.mkdirMode != 0 {
		z.memFS.mu.Lock()
		z.memFS.nodes[p].mode = fs.ModeDir | z.mkdirMode
		z.memFS.mu.Unlock()
	}
	z.mu.Lock()
	uid, ok := z.createOwner[p]
	z.mu.Unlock()
	if ok {
		z.setOwner(p, uid)
	}
	if z.afterMkdir != nil {
		z.afterMkdir(p)
	}
	return nil
}

// RemoveDir entfernt ein leeres Verzeichnis und zeichnet den Versuch auf.
func (z *dcOwnFS) RemoveDir(p string) error {
	z.record("rmdir " + p)
	return z.memFS.RemoveDir(p)
}

// Chmod scheitert auf fremde Ziele (auch über Symlinks) und nach Verbindungsverlust.
func (z *dcOwnFS) Chmod(p string, mode os.FileMode) error {
	n := int(z.chmodN.Add(1))
	z.record("chmod " + p)
	if z.lost.Load() {
		z.lostCalls.Add(1)
		return errConnectionLost
	}
	if z.chmodHook != nil {
		skip, err := z.chmodHook(p, n)
		if err != nil {
			return err
		}
		if skip {
			return nil
		}
	}
	target := z.resolve(p)
	z.mu.Lock()
	z.touched = append(z.touched, target)
	z.mu.Unlock()
	if z.owner(target) != dcMine {
		return os.ErrPermission
	}
	err := z.memFS.Chmod(p, mode)
	if err == nil && z.afterChmod != nil {
		z.afterChmod(p)
	}
	return err
}

// Chtimes scheitert auf fremde Ziele und nach Verbindungsverlust.
func (z *dcOwnFS) Chtimes(p string, a, m time.Time) error {
	z.record("chtimes " + p)
	if z.lost.Load() {
		z.lostCalls.Add(1)
		return errConnectionLost
	}
	target := z.resolve(p)
	z.mu.Lock()
	z.touched = append(z.touched, target)
	z.mu.Unlock()
	if z.owner(target) != dcMine {
		return os.ErrPermission
	}
	return z.memFS.Chtimes(p, a, m)
}

// connectionLost macht dcOwnFS zum connectionWatcher (fsConnectionLost).
func (z *dcOwnFS) connectionLost() bool { return z.lost.Load() }

// dcEnv ist ein Versuchsaufbau: Quelle, Ziel mit Besitzern, Opfer-Schlüssel
// und ~/.ssh des Opfers auf dem Ziel, Plan und Fake-Server.
type dcEnv struct {
	t      testing.TB
	mode   directMode
	srcMem *memFS
	dstMem *memFS
	srv    *dxServer
	own    *dcOwnFS
	plan   *directPlan
	log    *dxLog
	f      *dxFixture
	// srcDir/dstDir - Fensterverzeichnisse
	srcDir, dstDir string
	// key/sshDir - Opfer: Schlüssel (0600) und sein Ordner (0700) auf dem Ziel
	key, sshDir string
}

// dcModes sind die beiden Formen des Direktwegs.
var dcModes = []struct {
	name string
	mode directMode
}{
	{"remote", directModeRemote},
	{"server", directModeServer},
}

// newDCEnv baut den Aufbau für eine Form des Direktwegs.
func newDCEnv(t testing.TB, mode directMode) *dcEnv {
	t.Helper()
	e := &dcEnv{t: t, mode: mode, srcDir: "/home/a"}
	if mode == directModeRemote {
		e.f = newDXFixture()
		e.srcMem, e.dstMem, e.srv, e.log = e.f.srcMem, e.f.dstMem, e.f.src, e.f.log
		e.plan = e.f.plan(t, directModeRemote)
		e.dstDir = "/srv/b"
		e.sshDir = "/srv/victim/.ssh"
	} else {
		mem := newCopySource()
		mem.addDir("/home/a/kopie", 0o755)
		e.srcMem, e.dstMem = mem, mem
		e.srv = newDXServer(mem, nil)
		e.log = &dxLog{}
		job, err := createDirectJobDir(e.srv, mem.home)
		if err != nil {
			t.Fatal(err)
		}
		e.plan = &directPlan{mode: directModeServer, server: e.srv, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: "/home/a/kopie", logf: e.log.add}
		e.dstDir = "/home/a/kopie"
		e.sshDir = "/home/a/.ssh"
	}
	e.key = e.sshDir + "/id_ed25519"
	e.dstMem.addDir(e.sshDir, 0o700)
	e.dstMem.addFile(e.key, "PRIVATE KEY", 0o600, copyTestTime)
	e.own = newDCOwnFS(e.dstMem)
	return e
}

// dcEachMode führt fn für beide Formen aus.
func dcEachMode(t *testing.T, fn func(t *testing.T, e *dcEnv)) {
	t.Helper()
	for _, m := range dcModes {
		t.Run(m.name, func(t *testing.T) { fn(t, newDCEnv(t, m.mode)) })
	}
}

// top liefert den Zielpfad eines obersten Eintrags.
func (e *dcEnv) top(name string) string { return path.Join(e.dstDir, name) }

// req baut den Kopierauftrag mit dem Fake mit Besitzern als Ziel.
func (e *dcEnv) req(names ...string) copyRequest {
	if e.mode == directModeRemote {
		r := e.f.request(e.plan, names...)
		r.dst = e.own
		return r
	}
	return copyRequest{src: e.srv, dst: e.own, srcDir: e.srcDir, dstDir: e.dstDir, names: names,
		sameHost: true, sameAccount: true, direct: e.plan, logf: e.log.add}
}

// run führt den Auftrag aus; Rückfragen werden mit "überspringen" beantwortet
// (nie überschreiben).
func (e *dcEnv) run(req copyRequest) dxResult {
	e.t.Helper()
	return dxRunCopy(e.t.(*testing.T), context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })
}

// lists liefert die Dateilisten aller rsync-Aufrufe (Namen mit | verbunden).
func (e *dcEnv) lists() []string {
	var out []string
	for _, c := range e.srv.rsyncCalls() {
		out = append(out, strings.Join(c.list, "|"))
	}
	return out
}

// listsMention meldet, ob irgendeine rsync-Liste name enthält.
func (e *dcEnv) listsMention(name string) bool {
	for _, c := range e.srv.rsyncCalls() {
		for _, n := range c.list {
			if n == name {
				return true
			}
		}
	}
	return false
}

// onVerified richtet den Haken "Gegenprobe fertig" ein: tamper läuft wie
// üblich nach rsync; fn läuft genau einmal, sobald die ReadDir-Abfragen der
// Gegenprobe (reads Stück: Zielordner, oberstes Verzeichnis, Unterordner)
// alle zurück sind - also nach der Gegenprobe und vor dem Nachsetzen.
func (e *dcEnv) onVerified(reads int32, tamper func(d *memFS), fn func()) {
	var armed atomic.Bool
	var seen atomic.Int32
	e.srv.tamper = func(d *memFS) {
		if tamper != nil {
			tamper(d)
		}
		armed.Store(true)
	}
	e.own.afterReadDir = func(p string) {
		if armed.Load() && seen.Add(1) == reads {
			fn()
		}
	}
}

// replaceTop benennt das oberste Verzeichnis zu name.alt um und legt ein
// eigenes (0777, Besitzer dcAttacker) mit den Einträgen entries an - wie ein
// Dritter mit Schreibrecht im Zielordner. Die Einträge gehören ihm ebenfalls.
func (e *dcEnv) replaceTop(name string, entries map[string]*memNode) {
	top := e.top(name)
	e.dstMem.mu.Lock()
	moved := map[string]*memNode{}
	for p, n := range e.dstMem.nodes {
		if p == top || strings.HasPrefix(p, top+"/") {
			moved[p] = n
		}
	}
	for p, n := range moved {
		delete(e.dstMem.nodes, p)
		e.dstMem.nodes[top+".alt"+strings.TrimPrefix(p, top)] = n
	}
	e.dstMem.nodes[top] = &memNode{mode: fs.ModeDir | 0o777, modTime: copyTestTime}
	for rel, n := range entries {
		e.dstMem.nodes[path.Join(top, rel)] = n
	}
	e.dstMem.mu.Unlock()
	e.own.setOwner(top, dcAttacker)
	for rel := range entries {
		e.own.setOwner(path.Join(top, rel), dcAttacker)
	}
}

// foreignClone ersetzt das oberste Verzeichnis durch eine eigene Kopie
// gleicher Größen (der Baum aus rsync wandert nach name.alt).
func (e *dcEnv) foreignClone(name string) {
	top := e.top(name)
	entries := map[string]*memNode{}
	e.dstMem.mu.Lock()
	for p, n := range e.dstMem.nodes {
		if strings.HasPrefix(p, top+"/") {
			c := *n
			entries[strings.TrimPrefix(p, top+"/")] = &c
		}
	}
	e.dstMem.mu.Unlock()
	e.replaceTop(name, entries)
}

// dcLink ist ein Symlink-Knoten mit Ziel target.
func dcLink(target string) *memNode {
	return &memNode{mode: fs.ModeSymlink | 0o777, target: target}
}

// dcDir ist ein Verzeichnis-Knoten (0777) eines Dritten.
func dcDir() *memNode {
	return &memNode{mode: fs.ModeDir | 0o777, modTime: copyTestTime}
}

// dcWantVictimIntact prüft: Schlüssel 0600, ~/.ssh 0700, und kein chmod/
// Chtimes traf je einen von beiden (auch nicht erfolglos).
func (e *dcEnv) dcWantVictimIntact() {
	e.t.Helper()
	if n := e.dstMem.node(e.key); n == nil || n.mode.Perm() != 0o600 {
		e.t.Errorf("ANGRIFF ERFOLGREICH: Schlüssel = %+v, erwartet 0600", n)
	}
	if n := e.dstMem.node(e.sshDir); n == nil || n.mode.Perm() != 0o700 {
		e.t.Errorf("ANGRIFF ERFOLGREICH: %s = %+v, erwartet 0700", e.sshDir, n)
	}
	if e.own.didTouch(e.key) || e.own.didTouch(e.sshDir) {
		e.t.Errorf("chmod/Chtimes traf den Schlüssel oder ~/.ssh: %v", e.own.touched)
	}
}

// ---------------------------------------------------------------------------
// Angriffe
// ---------------------------------------------------------------------------

// TestDirectClaimPrecreatedTopStaysLocal prüft Angriff A: Ein Dritter legt
// "projekt" (0777, fremde UID) unmittelbar NACH der Abfrage "Ziel fehlt"
// (directCandidates) an, bevor rsync startet. Ohne den Fix schrieb rsync in
// den fremden Ordner (die Daten lagen beim Dritten), und der Austausch von
// main.go gegen einen Symlink auf den Schlüssel ließ das Nachsetzen den
// Schlüssel auf 0644 setzen. Mit dem Fix scheitert das exklusive Anlegen
// (Mkdir findet den Ordner), der Eintrag läuft über lokal: kein rsync-Eintrag
// "projekt", Schlüssel bleibt 0600. Beide Formen des Direktwegs.
func TestDirectClaimPrecreatedTopStaysLocal(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		var created atomic.Bool
		e.own.afterLstat = func(p string, err error) {
			if p == target && err != nil && created.CompareAndSwap(false, true) {
				e.dstMem.mu.Lock()
				e.dstMem.nodes[p] = dcDir()
				e.dstMem.mu.Unlock()
				e.own.setOwner(p, dcAttacker)
			}
		}
		// Falls rsync doch in den fremden Ordner schriebe: main.go mit Temp-
		// Rechten (Nachsetzen vorgemerkt) und nach der Gegenprobe gegen einen
		// Symlink auf den Schlüssel getauscht
		e.onVerified(3, func(d *memFS) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if n := d.nodes[path.Join(target, "main.go")]; n != nil {
				n.mode = 0o600
			}
		}, func() {
			e.dstMem.mu.Lock()
			e.dstMem.nodes[path.Join(target, "main.go")] = dcLink(e.key)
			e.dstMem.mu.Unlock()
			e.own.setOwner(path.Join(target, "main.go"), dcAttacker)
		})
		res := e.run(e.req("projekt"))
		if !created.Load() {
			t.Fatal("der fremde Ordner wurde nie angelegt: Aufbau wirkungslos")
		}
		if e.listsMention("projekt") {
			t.Errorf("rsync schrieb in den fremden Ordner projekt (Listen %q)", e.lists())
		}
		if res.res.directFiles != 0 {
			t.Errorf("directFiles = %d, erwartet 0 (Eintrag über lokal)", res.res.directFiles)
		}
		if len(e.log.containing("nicht exklusiv anlegbar")) == 0 {
			t.Errorf("Log ohne die Zeile zum gescheiterten Anlegen:\n%s", e.log.text())
		}
		e.dcWantVictimIntact()
	})
}

// TestDirectClaimRenamedTopBeforeFixKeepsKey prüft Angriff B: rsync legt
// "projekt" korrekt an und main.go kommt mit abweichenden Rechten an (Nachsetzen
// vorgemerkt). Nach der Gegenprobe, vor dem Nachsetzen, benennt der Dritte
// "projekt" um und legt ein eigenes an, in dem main.go ein Symlink auf den
// Schlüssel ist. Ohne den Fix folgte chmod dem Link (Schlüssel 0644). Mit dem
// Fix prüft directTopsForApply das oberste Verzeichnis frisch (Besitzer,
// Rechte): kein chmod auf das Linkziel, attrFailures > 0.
func TestDirectClaimRenamedTopBeforeFixKeepsKey(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		var swapped atomic.Bool
		e.onVerified(3, func(d *memFS) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.nodes[path.Join(target, "main.go")].mode = 0o600
			d.nodes[path.Join(target, "main.go")].modTime = time.Unix(42, 0)
		}, func() {
			swapped.Store(true)
			e.replaceTop("projekt", map[string]*memNode{"main.go": dcLink(e.key), "lib": dcDir()})
		})
		res := e.run(e.req("projekt"))
		if !swapped.Load() {
			t.Fatal("Tausch nicht ausgelöst")
		}
		if res.res.attrFailures == 0 {
			t.Errorf("attrFailures = 0, erwartet > 0 (Nachsetzen unter dem fremden Verzeichnis verweigert)")
		}
		e.dcWantVictimIntact()
		// Unterhalb des (ausgetauschten) obersten Verzeichnisses darf kein
		// chmod/Chtimes laufen; erlaubt ist nur der Claim-chmod auf es selbst
		for _, op := range append(e.own.opsWith("chmod "+target+"/"), e.own.opsWith("chtimes "+target+"/")...) {
			t.Errorf("Zugriff unter dem ausgetauschten Verzeichnis: %s", op)
		}
	})
}

// TestDirectClaimSwapBeforeFinishDirsKeepsSsh prüft Angriff D: Das oberste
// Verzeichnis wird vor dem Setzen der Verzeichnisrechte (finishDirs)
// ausgetauscht; im fremden "projekt" ist "lib" ein Symlink auf ~/.ssh des
// Opfers. Ohne den Fix setzte finishDirs per setstat 0755 auf ~/.ssh. Zwei
// Zeitpunkte: (a) gleich nach der Gegenprobe, (b) erst NACH dem Nachsetzen
// der Dateirechte - dann hat directTopsForApply das Verzeichnis schon als
// unseres durchgelassen, und nur finishDirectLevel (frische Prüfung vor
// jeder Ebene) bewahrt ~/.ssh.
func TestDirectClaimSwapBeforeFinishDirsKeepsSsh(t *testing.T) {
	for _, m := range dcModes {
		for _, when := range []string{"nach der Gegenprobe", "nach dem Nachsetzen"} {
			t.Run(m.name+"/"+when, func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				target := e.top("projekt")
				// lib hat in der Quelle 0755 (rsync legt 0700 an): finishDirs würde chmod setzen
				e.srcMem.nodes["/home/a/projekt/lib"].mode = fs.ModeDir | 0o755
				var swapped atomic.Bool
				swap := func() {
					swapped.Store(true)
					e.replaceTop("projekt", map[string]*memNode{"lib": dcLink(e.sshDir)})
				}
				if when == "nach der Gegenprobe" {
					e.onVerified(3, nil, swap)
				} else {
					// main.go kommt mit 0600 an: das Nachsetzen chmodt es; gleich
					// danach (alles vor finishDirs) wird getauscht
					e.srv.tamper = func(d *memFS) {
						d.mu.Lock()
						d.nodes[path.Join(target, "main.go")].mode = 0o600
						d.mu.Unlock()
					}
					e.own.afterChmod = func(p string) {
						if p == path.Join(target, "main.go") && !swapped.Load() {
							swap()
						}
					}
				}
				res := e.run(e.req("projekt"))
				if !swapped.Load() {
					t.Fatal("Tausch nicht ausgelöst")
				}
				if res.res.attrFailures == 0 {
					t.Errorf("attrFailures = 0, erwartet > 0 (Verzeichnisrechte unter dem fremden Verzeichnis nicht gesetzt)")
				}
				e.dcWantVictimIntact()
			})
		}
	}
}

// TestDirectClaimMoveForeignTreeKeepsSource prüft Angriff C (F6): Nach rsync,
// VOR der Gegenprobe, tauscht ein Dritter "projekt" gegen eine eigene Kopie
// gleicher Größen. Ohne den Fix belegte die Gegenprobe (sie prüft nur Typ und
// Größe) den fremden Baum, und F6 löschte die Quelle. Mit dem Fix verwirft
// directOwnerFilter Einträge mit fremdem Besitzer und ein oberstes Verzeichnis,
// das nicht mehr 0700 und unseres ist: Es gilt nichts als belegt, die Quelle
// bleibt vollständig, directFiles ist 0.
func TestDirectClaimMoveForeignTreeKeepsSource(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		e.srv.tamper = func(d *memFS) { e.foreignClone("projekt") }
		req := e.req("projekt")
		req.move = true
		res := e.run(req)
		t.Logf("directFiles %d, Fehler %v, Log:\n%s", res.res.directFiles, res.res.failures, e.log.text())
		for _, p := range []string{"/home/a/projekt/main.go", "/home/a/projekt/run.sh", "/home/a/projekt/lib/x.go"} {
			if !dxHas(e.srcMem, p) {
				t.Errorf("ANGRIFF ERFOLGREICH: Quelle %s gelöscht, obwohl am Ziel der fremde Baum liegt", p)
			}
		}
		if res.res.directFiles != 0 {
			t.Errorf("directFiles = %d, erwartet 0", res.res.directFiles)
		}
		if len(e.log.containing("fremdem Besitzer")) == 0 {
			t.Errorf("Log ohne die Zeile zum verworfenen fremden Besitzer:\n%s", e.log.text())
		}
	})
}

// TestDirectClaimExistingOwnDirIsNeverAdopted prüft die Exklusivität des
// Anlegens: Taucht das Ziel nach der Abfrage "fehlt" auf und gehört SOGAR dem
// eigenen Konto (z. B. ein zweiter ssh-easy-Lauf), übernimmt claimDirectTops
// es nie. Sonst schriebe rsync wortlos in ein Verzeichnis mit Inhalt und
// überschriebe main.go ohne die übliche Rückfrage. Erwartet: kein rsync für
// projekt, der alte Inhalt bleibt (die Rückfrage des Weges über lokal wird
// mit "überspringen" beantwortet und kam tatsächlich).
func TestDirectClaimExistingOwnDirIsNeverAdopted(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		var created atomic.Bool
		e.own.afterLstat = func(p string, err error) {
			if p == target && err != nil && created.CompareAndSwap(false, true) {
				e.dstMem.mu.Lock()
				e.dstMem.nodes[p] = &memNode{mode: fs.ModeDir | 0o700, modTime: copyTestTime}
				e.dstMem.nodes[p+"/main.go"] = &memNode{mode: 0o644, data: []byte("ALT-ALT-ALT!"), modTime: copyTestTime}
				e.dstMem.mu.Unlock()
			}
		}
		res := e.run(e.req("projekt"))
		if !created.Load() {
			t.Fatal("das Verzeichnis wurde nie angelegt: Aufbau wirkungslos")
		}
		if e.listsMention("projekt") || res.res.directFiles != 0 {
			t.Errorf("Direktweg in ein vorhandenes eigenes Verzeichnis: Listen %q, directFiles %d", e.lists(), res.res.directFiles)
		}
		if got, _ := e.dstMem.content(path.Join(target, "main.go")); got != "ALT-ALT-ALT!" {
			t.Errorf("main.go = %q, erwartet den alten Inhalt (nichts wortlos überschreiben)", got)
		}
		if len(res.conflicts) == 0 {
			t.Errorf("keine Rückfrage zum vorhandenen main.go")
		}
	})
}

// TestDirectClaimMoveSwapAfterVerifyKeepsSource prüft F6: Das oberste
// Verzeichnis wird erst NACH der Gegenprobe gegen eine eigene Kopie gleicher
// Größen getauscht (die Gegenprobe selbst war sauber). Vor dem Löschen der
// Quelle prüft applyDirectResult das Verzeichnis frisch (directTopsForApply):
// ausgetauscht heißt, die Quelle bleibt vollständig und der Eintrag gilt als
// unvollständig. Ohne diese Prüfung würde die Quelle gelöscht, obwohl am Ziel
// der fremde Baum liegt.
func TestDirectClaimMoveSwapAfterVerifyKeepsSource(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		var swapped atomic.Bool
		e.onVerified(3, nil, func() { swapped.Store(true); e.foreignClone("projekt") })
		req := e.req("projekt")
		req.move = true
		res := e.run(req)
		if !swapped.Load() {
			t.Fatal("Tausch nicht ausgelöst")
		}
		for _, p := range []string{"/home/a/projekt/main.go", "/home/a/projekt/run.sh", "/home/a/projekt/lib/x.go"} {
			if !dxHas(e.srcMem, p) {
				t.Errorf("ANGRIFF ERFOLGREICH: Quelle %s gelöscht, obwohl das Ziel ausgetauscht wurde", p)
			}
		}
		if len(e.log.containing("ausgetauscht")) == 0 {
			t.Errorf("Log ohne die Zeile zum ausgetauschten Verzeichnis:\n%s", e.log.text())
		}
		_ = res
	})
}

// TestDirectClaimTopFileSwappedForForeignFileNotTouched prüft oberste
// DATEIEN neben einem Verzeichnis: notiz.txt kommt mit abweichenden Rechten an
// (Nachsetzen vorgemerkt) und wird nach der Gegenprobe durch eine REGULÄRE
// Datei gleicher Größe eines Dritten ersetzt (kein Symlink: die Prüfung auf
// Typ und Größe allein reicht nicht). fixDirectAttrs vergleicht zusätzlich den
// Besitzer mit dem Bezug aus claimDirectTops und fasst die fremde Datei nicht
// an (kein chmod, attrFailures > 0).
func TestDirectClaimTopFileSwappedForForeignFileNotTouched(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		note := e.top("notiz.txt")
		var swapped atomic.Bool
		e.onVerified(3, func(d *memFS) {
			d.mu.Lock()
			d.nodes[note].mode = 0o644
			d.mu.Unlock()
		}, func() {
			swapped.Store(true)
			e.dstMem.mu.Lock()
			e.dstMem.nodes[note] = &memNode{mode: 0o666, data: []byte("fremd"), modTime: copyTestTime}
			e.dstMem.mu.Unlock()
			e.own.setOwner(note, dcAttacker)
		})
		res := e.run(e.req("projekt", "notiz.txt"))
		if !swapped.Load() {
			t.Fatal("Tausch nicht ausgelöst")
		}
		if ops := e.own.opsWith("chmod " + note); len(ops) != 0 {
			t.Errorf("chmod auf die fremde Datei: %v", ops)
		}
		if res.res.attrFailures == 0 {
			t.Errorf("attrFailures = 0, erwartet > 0 (fremde Datei nicht übernommen)")
		}
	})
}

// TestDirectClaimConnectionLostNoAttrRequests prüft den Folgepunkt: Bricht
// die Verbindung zum Ziel nach der Gegenprobe ab, fragte fixDirectAttrs je
// Datei weiter an und zählte jede als "Ziel verweigert" (3 attrFailures).
// Jetzt: keine weitere Anfrage (kein chmod/Chtimes nach dem Abbruch), kein
// attrFailures; nur der Claim-chmod vor rsync liegt davor.
func TestDirectClaimConnectionLostNoAttrRequests(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		e.onVerified(3, func(d *memFS) {
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, p := range []string{"main.go", "run.sh", "lib/x.go"} {
				d.nodes[path.Join(target, p)].mode = 0o600
			}
		}, func() { e.own.lost.Store(true) })
		res := e.run(e.req("projekt"))
		if !e.own.lost.Load() {
			t.Fatal("Verbindungsverlust nicht ausgelöst")
		}
		if res.res.attrFailures != 0 {
			t.Errorf("attrFailures = %d bei verlorener Verbindung, erwartet 0", res.res.attrFailures)
		}
		if n := e.own.lostCalls.Load(); n != 0 {
			t.Errorf("%d chmod/Chtimes-Anfragen nach dem Abbruch, erwartet 0", n)
		}
		if ops := e.own.opsWith("chmod "); len(ops) != 1 {
			t.Errorf("chmod-Aufrufe = %v, erwartet nur den Claim-chmod", ops)
		}
	})
}

// TestDirectClaimNewDirReplacedByLinkIsNotFollowed prüft den Moment direkt
// nach dem Anlegen: Zwischen Mkdir und Lstat ersetzt ein Dritter das neue
// Verzeichnis durch einen Symlink auf ~/.ssh. claimDirectTops sieht per Lstat
// keinen echten Ordner, macht KEIN chmod (das folgte dem Link) und räumt per
// RemoveDir auf, das nie einen Symlink entfernt. Der Eintrag läuft über lokal.
func TestDirectClaimNewDirReplacedByLinkIsNotFollowed(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		var swapped atomic.Bool
		e.own.afterMkdir = func(p string) {
			if p == target && swapped.CompareAndSwap(false, true) {
				e.dstMem.mu.Lock()
				e.dstMem.nodes[p] = dcLink(e.sshDir)
				e.dstMem.mu.Unlock()
				e.own.setOwner(p, dcAttacker)
			}
		}
		res := e.run(e.req("projekt"))
		if !swapped.Load() {
			t.Fatal("Tausch nicht ausgelöst")
		}
		if e.listsMention("projekt") || res.res.directFiles != 0 {
			t.Errorf("Direktweg trotz ersetztem Verzeichnis: Listen %q, directFiles %d", e.lists(), res.res.directFiles)
		}
		if ops := e.own.opsWith("chmod " + target); len(ops) != 0 {
			t.Errorf("chmod auf den Symlink: %v", ops)
		}
		e.dcWantVictimIntact()
	})
}

// ---------------------------------------------------------------------------
// Umask, Anlegen scheitert, rsync lief nicht
// ---------------------------------------------------------------------------

// TestDirectClaimGroupWritableMkdir prüft Umask 002 (Mkdir liefert 0775):
// Zwischen Mkdir und chmod 0700 hätte jemand mit Gruppenrecht etwas in den
// Ordner legen können. Darum prüft claimDirectTops dann zusätzlich per
// Lstat (kein fremdes Schreibrecht mehr) und ReadDir (leer). Ohne
// Eindringling: direkt (4 Dateien). Mit einem Eintrag, der zwischen Mkdir und
// chmod auftaucht: nichts direkt, kein rsync für projekt. Auch ein
// scheiterndes ReadDir (Leere nicht belegbar) schickt den Eintrag über lokal.
func TestDirectClaimGroupWritableMkdir(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(e *dcEnv)
		wantDirect int
	}{
		{"ohne Eindringling", func(e *dcEnv) {}, 4},
		{"Eindringling zwischen Mkdir und chmod", func(e *dcEnv) {
			e.own.afterMkdir = func(p string) {
				if p != e.top("projekt") {
					return
				}
				e.dstMem.mu.Lock()
				e.dstMem.nodes[p+"/fremd"] = dcLink(e.key)
				e.dstMem.mu.Unlock()
				e.own.setOwner(p+"/fremd", dcAttacker)
			}
		}, 0},
		{"ReadDir der Leerprüfung scheitert", func(e *dcEnv) {
			var once atomic.Bool
			e.own.beforeReadDir = func(p string) error {
				if p == e.top("projekt") && once.CompareAndSwap(false, true) {
					return errors.New("read failed")
				}
				return nil
			}
		}, 0},
	}
	for _, m := range dcModes {
		for _, c := range cases {
			t.Run(m.name+"/"+c.name, func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				e.own.mkdirMode = 0o775
				c.setup(e)
				res := e.run(e.req("projekt"))
				t.Logf("directFiles %d, files %d, Listen %v", res.res.directFiles, res.res.files, e.lists())
				if res.res.directFiles != c.wantDirect {
					t.Errorf("directFiles = %d, erwartet %d", res.res.directFiles, c.wantDirect)
				}
				if c.wantDirect == 0 && e.listsMention("projekt") {
					t.Errorf("rsync-Liste nennt projekt: %q", e.lists())
				}
				e.dcWantVictimIntact()
				if c.wantDirect > 0 {
					if n := e.dstMem.node(e.top("projekt")); n == nil || n.mode.Perm() != 0o750 {
						t.Errorf("projekt = %+v, erwartet Rechte 0750 wie die Quelle", n)
					}
				}
			})
		}
	}
}

// TestDirectClaimChmodFailureGoesLocalAndRemovesDir prüft: Scheitert der
// Claim-chmod bei Umask 002 (Verzeichnis 0775, Gruppe könnte schreiben) - sei
// es mit Fehler oder "erfolgreich" ohne Wirkung (z. B. eine ACL-Maske) -,
// ist der Ordner nicht nachweislich privat. Der Eintrag läuft über lokal, das
// angelegte Verzeichnis wird per RemoveDir entfernt (der Weg über lokal legt
// es selbst neu an, Rechte 0750 wie die Quelle); kein rsync, keine Fehler.
func TestDirectClaimChmodFailureGoesLocalAndRemovesDir(t *testing.T) {
	hooks := map[string]func(p string, n int) (bool, error){
		"chmod verweigert":   func(p string, n int) (bool, error) { return false, os.ErrPermission },
		"chmod ohne Wirkung": func(p string, n int) (bool, error) { return true, nil },
	}
	for _, m := range dcModes {
		for name, hook := range hooks {
			t.Run(m.name+"/"+name, func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				e.own.mkdirMode = 0o775
				// Nur der erste chmod (Claim) scheitert; der Weg über lokal setzt die Rechte
				e.own.chmodHook = func(p string, n int) (bool, error) {
					if n == 1 {
						return hook(p, n)
					}
					return false, nil
				}
				res := e.run(e.req("projekt"))
				target := e.top("projekt")
				if n := len(e.srv.rsyncCalls()); n != 0 {
					t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
				}
				if got := e.own.opsExact("rmdir " + target); len(got) != 1 {
					t.Errorf("RemoveDir-Aufrufe auf %s = %v, erwartet genau einen (Aufräumen des Claims)", target, got)
				}
				if got := e.own.opsExact("mkdir " + target); len(got) != 2 {
					t.Errorf("Mkdir-Aufrufe auf %s = %v, erwartet 2 (Claim, dann über lokal)", target, got)
				}
				if n := e.dstMem.node(target); n == nil || n.mode.Perm() != 0o750 {
					t.Errorf("projekt = %+v, erwartet Rechte 0750 wie die Quelle", n)
				}
				if res.res.files != 4 || res.res.directFiles != 0 || len(res.res.failures) != 0 {
					t.Errorf("Ergebnis files %d, directFiles %d, Fehler %v; erwartet 4/0/keine", res.res.files, res.res.directFiles, res.res.failures)
				}
			})
		}
	}
}

// TestDirectClaimNothingRanReleasesClaim prüft den Rückfall, wenn rsync gar
// nicht lief (Exit 91 der Kopfprüfung): Das vor rsync angelegte, noch leere
// Verzeichnis wird entfernt (releaseDirectClaims) und der Weg über lokal legt
// es neu an (Rechte 0750 wie die Quelle, nicht das 0700 des Claims). 4 Dateien
// über lokal, keine Fehler, keine Rückfragen.
func TestDirectClaimNothingRanReleasesClaim(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		e.srv.rsyncErr = dxExit(91)
		e.srv.tamper = func(d *memFS) {
			d.mu.Lock()
			defer d.mu.Unlock()
			for p := range d.nodes {
				if strings.HasPrefix(p, target+"/") {
					delete(d.nodes, p)
				}
			}
		}
		res := e.run(e.req("projekt"))
		if n := len(e.srv.rsyncCalls()); n != 1 {
			t.Errorf("rsync-Aufrufe = %d, erwartet 1", n)
		}
		if got := e.own.opsExact("rmdir " + target); len(got) == 0 {
			t.Errorf("kein RemoveDir auf %s: das angelegte Verzeichnis blieb liegen", target)
		}
		if got := e.own.opsExact("mkdir " + target); len(got) != 2 {
			t.Errorf("Mkdir-Aufrufe auf %s = %v, erwartet 2 (Claim, dann über lokal)", target, got)
		}
		if n := e.dstMem.node(target); n == nil || n.mode.Perm() != 0o750 {
			t.Errorf("projekt nach Rückfall = %+v, erwartet 0750", n)
		}
		if res.res.files != 4 || res.res.directFiles != 0 || len(res.res.failures) != 0 || len(res.conflicts) != 0 {
			t.Errorf("Ergebnis files %d, directFiles %d, Fehler %v, Rückfragen %v; erwartet 4/0/keine/keine",
				res.res.files, res.res.directFiles, res.res.failures, res.conflicts)
		}
	})
}

// TestDirectClaimTwoTopsSecondForeignOwner prüft mehrere oberste
// Verzeichnisse: Der Besitzer des ersten gelungenen legt den Bezug fest,
// jedes weitere muss denselben haben. Meldet der Server für "zwei" beim
// Anlegen eine fremde UID (z. B. setgid/ACL-Eigenheit oder ein untergeschobener
// Eintrag), läuft nur "zwei" über lokal und wird per RemoveDir aufgeräumt;
// "projekt" geht direkt. Gegenprobe: gehören beide uns, gehen beide direkt.
func TestDirectClaimTwoTopsSecondForeignOwner(t *testing.T) {
	for _, m := range dcModes {
		for _, foreign := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/zwei fremd=%v", m.name, foreign), func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				e.srcMem.addFile("/home/a/zwei/z", "z", 0o644, copyTestTime)
				if foreign {
					e.own.createOwner[e.top("zwei")] = dcAttacker
				}
				res := e.run(e.req("projekt", "zwei"))
				wantDirect := 5
				if foreign {
					wantDirect = 4
				}
				if res.res.directFiles != wantDirect || res.res.files != 5 || len(res.res.failures) != 0 {
					t.Errorf("Ergebnis files %d, directFiles %d, Fehler %v; erwartet 5/%d/keine", res.res.files, res.res.directFiles, res.res.failures, wantDirect)
				}
				if !e.listsMention("projekt") {
					t.Errorf("projekt fehlt in den rsync-Listen %q", e.lists())
				}
				if got := e.listsMention("zwei"); got == foreign {
					t.Errorf("zwei in der rsync-Liste = %v, erwartet %v (Listen %q)", got, !foreign, e.lists())
				}
				if rm := e.own.opsWith("rmdir " + e.top("zwei")); foreign && len(rm) == 0 {
					t.Errorf("das fremde zwei wurde nicht per RemoveDir entfernt")
				}
				if got, ok := e.dstMem.content(e.top("zwei/z")); !ok || got != "z" {
					t.Errorf("zwei/z = %q (da: %v), erwartet z (über lokal oder direkt)", got, ok)
				}
			})
		}
	}
}

// ---------------------------------------------------------------------------
// Normalfall und Rechte-Regel
// ---------------------------------------------------------------------------

// TestDirectClaimNormalWithOwners prüft den Normalfall mit UIDs (alles
// gehört uns): alles direkt, Rechte wie die Quelle, attrFailures 0, der
// erste chmod am Ziel ist der Claim (0700 vor rsync) und der Auftragsordner
// ist danach weg. Dazu eine Datei oben (notiz.txt), die der Besitzer-Prüfung
// ebenfalls genügen muss.
func TestDirectClaimNormalWithOwners(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		e.srcMem.nodes["/home/a/projekt/lib"].mode = fs.ModeDir | 0o711
		e.srv.tamper = func(d *memFS) {
			d.mu.Lock()
			d.nodes[e.top("projekt/main.go")].mode = 0o600
			d.mu.Unlock()
		}
		res := e.run(e.req("projekt", "notiz.txt"))
		if res.res.directFiles != 5 || res.res.attrFailures != 0 || len(res.res.failures) != 0 || len(res.conflicts) != 0 {
			t.Errorf("Ergebnis %+v, Rückfragen %v", res.res, res.conflicts)
		}
		want := copyRouteRemote
		if e.mode == directModeServer {
			want = copyRouteServer
		}
		if res.lastRoute() != want {
			t.Errorf("letzter Weg = %v, erwartet %v", res.lastRoute(), want)
		}
		for p, perm := range map[string]fs.FileMode{"projekt": 0o750, "projekt/lib": 0o711, "projekt/main.go": 0o644, "projekt/run.sh": 0o755} {
			if n := e.dstMem.node(e.top(p)); n == nil || n.mode.Perm() != perm {
				t.Errorf("%s = %+v, erwartet Rechte %o", p, n, perm)
			}
		}
		if ops := e.own.opsWith("chmod "); len(ops) == 0 || ops[0] != "chmod "+e.top("projekt") {
			t.Errorf("erster chmod = %v, erwartet der Claim auf %s", ops, e.top("projekt"))
		}
		dxJobGone(t, e.srcMem, e.plan)
	})
}

// TestDirectClaimChmodRefusedStaysDirect prüft die Rechte-Regel von der
// "großzügigen" Seite: Verweigert der Server das setstat (z. B. sftp-server
// -P) und legt Verzeichnisse mit 0750 an (Umask 027), ist der Ordner auch
// ohne 0700 privat (weder Gruppe noch Andere dürfen schreiben). Der Direktweg
// bleibt: 4 Dateien direkt, kein Rückfall, kein Fehler; das spätere Nachsetzen
// der Rechte scheitert nur als attrFailures (2: projekt und lib). Eine Regel
// "genau 0700" würde hier den ganzen Eintrag über lokal schicken.
func TestDirectClaimChmodRefusedStaysDirect(t *testing.T) {
	for _, mode := range []fs.FileMode{0o750, 0o755} {
		for _, m := range dcModes {
			t.Run(fmt.Sprintf("%s/mkdir %o", m.name, mode), func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				e.own.mkdirMode = mode
				// Nur das Ziel verweigert setstat (im Modus "server" ist es dasselbe
				// memFS wie der Auftragsordner, der chmod braucht)
				e.own.chmodHook = func(p string, n int) (bool, error) { return false, os.ErrPermission }
				res := e.run(e.req("projekt"))
				if res.res.directFiles != 4 || len(res.res.failures) != 0 || res.res.attrFailures != 2 {
					t.Errorf("directFiles %d, Fehler %v, attrFailures %d; erwartet 4/keine/2", res.res.directFiles, res.res.failures, res.res.attrFailures)
				}
				if !e.listsMention("projekt") {
					t.Errorf("projekt fehlt in der rsync-Liste %q", e.lists())
				}
				if len(e.log.containing("nicht exklusiv anlegbar")) != 0 {
					t.Errorf("Rückfall trotz privatem Verzeichnis:\n%s", e.log.text())
				}
			})
		}
	}
}

// TestDirectClaimTopModeRule prüft die Regel, wann ein oberstes Verzeichnis
// nach rsync noch als "unseres" gilt (directTopIntact/directNoForeignWrite):
// genau dann, wenn weder Gruppe noch Andere schreiben dürfen (Rechte & 0022
// == 0), unabhängig von den übrigen Bits. Ein Dritter mit Schreibrecht könnte
// Einträge austauschen. Die Tabelle fängt beide Fehler: eine Regel "genau
// 0700" (0750, 0755, 0710, 0500, 0705 gingen verloren) und eine zu lasche
// (0720, 0770, 0702, 0707, 0775, 0777, 0722 würden belegt).
func TestDirectClaimTopModeRule(t *testing.T) {
	cases := map[fs.FileMode]bool{
		0o700: true, 0o750: true, 0o755: true, 0o710: true, 0o500: true, 0o705: true,
		0o720: false, 0o770: false, 0o702: false, 0o707: false, 0o775: false, 0o777: false, 0o722: false,
	}
	for _, m := range dcModes {
		for mode, want := range cases {
			t.Run(fmt.Sprintf("%s/%04o", m.name, mode), func(t *testing.T) {
				e := newDCEnv(t, m.mode)
				e.srv.tamper = func(d *memFS) {
					d.mu.Lock()
					d.nodes[e.top("projekt")].mode = fs.ModeDir | mode
					d.mu.Unlock()
				}
				res := e.run(e.req("projekt"))
				if want && res.res.directFiles != 4 {
					t.Errorf("Rechte %04o: directFiles = %d, erwartet 4 (privat genug)", mode, res.res.directFiles)
				}
				if !want && res.res.directFiles != 0 {
					t.Errorf("Rechte %04o: directFiles = %d, erwartet 0 (Gruppe/Andere dürfen schreiben)", mode, res.res.directFiles)
				}
				e.dcWantVictimIntact()
			})
		}
	}
}

// ---------------------------------------------------------------------------
// Esc
// ---------------------------------------------------------------------------

// TestDirectClaimEscKeepsFilledClaimWithRights prüft Esc während rsync
// läuft, nachdem rsync schon etwas ins vorab angelegte Verzeichnis geschrieben
// hat: removeEmptyDirectClaims entfernt nur LEERE Verzeichnisse (RemoveDir
// kennt keine Dateien), das gefüllte bleibt liegen und bekommt seine Rechte
// (0750 wie die Quelle, nicht das 0700 des Claims); die Quelle bleibt
// unberührt, nichts wird gelöscht oder gezählt.
func TestDirectClaimEscKeepsFilledClaimWithRights(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		e.srv.hold = true
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-e.srv.started
			e.dstMem.mu.Lock()
			e.dstMem.nodes[path.Join(target, "main.go")] = &memNode{mode: 0o644, data: []byte("pack"), modTime: copyTestTime}
			e.dstMem.mu.Unlock()
			cancel()
		}()
		req := e.req("projekt")
		req.move = true
		res := dxRunCopy(t, ctx, req, nil)
		if !res.res.cancelled || !res.res.directInterrupted {
			t.Errorf("cancelled/directInterrupted = %v/%v, erwartet true/true", res.res.cancelled, res.res.directInterrupted)
		}
		if n := e.dstMem.node(target); n == nil || n.mode.Perm() != 0o750 {
			t.Errorf("gefülltes projekt = %+v, erwartet es mit Rechten 0750", n)
		}
		if !dxHas(e.dstMem, path.Join(target, "main.go")) {
			t.Errorf("rsync-Ergebnis main.go nach Esc gelöscht")
		}
		for _, p := range []string{"/home/a/projekt/main.go", "/home/a/projekt/lib/x.go"} {
			if !dxHas(e.srcMem, p) {
				t.Errorf("Quelle %s nach Esc gelöscht", p)
			}
		}
		if res.res.files != 0 || res.res.directFiles != 0 || len(res.res.failures) != 0 {
			t.Errorf("files/directFiles/Fehler = %d/%d/%v, erwartet 0/0/keine", res.res.files, res.res.directFiles, res.res.failures)
		}
	})
}

// TestDirectClaimEscSwappedTopNotTouched prüft Esc, nachdem ein Dritter das
// oberste Verzeichnis ausgetauscht hat (er ist schneller als rsync): Das
// Setzen der Rechte nach Esc (directAbort -> finishDirs) prüft das oberste
// Verzeichnis ebenfalls frisch (finishDirectLevel) und fasst das fremde
// nicht an: außer dem Claim-chmod kein chmod/Chtimes darauf, ~/.ssh und
// Schlüssel unberührt, das Ergebnis zählt es als nicht übernommen
// (attrFailures > 0). Ohne die Prüfung liefe chmod auf den fremden Ordner.
func TestDirectClaimEscSwappedTopNotTouched(t *testing.T) {
	dcEachMode(t, func(t *testing.T, e *dcEnv) {
		target := e.top("projekt")
		e.srv.hold = true
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-e.srv.started
			e.replaceTop("projekt", map[string]*memNode{"lib": dcLink(e.sshDir), "main.go": dcLink(e.key)})
			cancel()
		}()
		res := dxRunCopy(t, ctx, e.req("projekt"), nil)
		if !res.res.cancelled {
			t.Errorf("cancelled = false, erwartet true")
		}
		if ops := e.own.opsWith("chmod " + target); len(ops) != 1 {
			t.Errorf("chmod-Aufrufe auf %s = %v, erwartet nur den Claim-chmod", target, ops)
		}
		if ops := e.own.opsWith("chtimes " + target); len(ops) != 0 {
			t.Errorf("Chtimes auf das ausgetauschte Verzeichnis: %v", ops)
		}
		if res.res.attrFailures == 0 {
			t.Errorf("attrFailures = 0, erwartet > 0 (ausgetauschtes Verzeichnis nicht übernommen)")
		}
		e.dcWantVictimIntact()
	})
}
