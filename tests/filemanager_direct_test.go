// Paket main - Tests: Entscheidung und Bausteine der Direktübertragung (Build 94, T6)
//
// Prüft src/filemanager_direct.go und src/filemanager_direct_exec.go ohne
// Netz (Testfälle TF4.1 bis TF4.5 des Plans research/plan-build94.md):
//   - TF4.1 decideDirect: jeder Grund einzeln, feste Reihenfolge, "offen",
//     gleiches Konto, Texte und Logzeilen je Grund
//   - TF4.2 parseDirectProbe/versionAtLeast: rsync- und OpenSSH-Grenzen,
//     BusyBox, fehlendes rsync, Müll
//   - TF4.3 validDirect*, buildDirectSSHConfig (auch gegen das echte
//     "ssh -G"), directJobInput, feste Befehlstexte
//   - TF4.4 Auftragsordner im Speicher: Rechte, O_EXCL, Symlink, Löschen nur
//     fester Namen, Aufräumen alter Ordner
//   - TF4.5 rsync-Ausgabe: gemischte Zeilenenden über Write-Grenzen, Trenner,
//     Suffix, riesige und fehlende Zahlen, überlange Zeilen, Kürzung
//
// Server-Daten sind nicht vertrauenswürdig: Jeder Parser bekommt auch Müll,
// absurd lange und bösartig gebaute Eingaben.
//
// @author Kurt Ingwer
// @date   2026-12-09 15:05
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// dxRunes baut einen String aus Zeichencodes (ohne Escapes im Quelltext;
// source_hygiene_test.go verbietet unsichtbare Zeichen im Quelltext).
func dxRunes(codes ...rune) string { return string(codes) }

// ---------------------------------------------------------------------------
// TF4.1 decideDirect
// ---------------------------------------------------------------------------

// dxOKFacts liefert Bedingungen, bei denen alles erfüllt ist (remote =
// Server 1 -> Server 2, sonst gleiches Konto).
func dxOKFacts(remote bool) directFacts {
	f := directFacts{
		sourceServer: true, targetServer: true, sameAccount: !remote,
		killProbe: checkOK, jobDir: checkOK, reach: checkOK,
		sourceProbe: &directProbe{linux: true, rsync: [3]int{3, 5, 2}},
	}
	if remote {
		f.sourceProbe.ssh = [2]int{10, 2}
		f.targetKey, f.knownHosts, f.targetConfig = checkOK, checkOK, checkOK
		f.targetProbe = &directProbe{linux: true, rsync: [3]int{3, 2, 7}}
		f.sourceConnect = checkOK
		f.forward = checkOK
	}
	return f
}

// TestDirectDecideAllOK prüft: Sind alle Bedingungen erfüllt, ist das
// Ergebnis directOK - bei Server 1 -> Server 2 und beim gleichen Konto.
func TestDirectDecideAllOK(t *testing.T) {
	for _, remote := range []bool{true, false} {
		if got := decideDirect(dxOKFacts(remote)); got != directOK {
			t.Errorf("remote=%v: %v, erwartet directOK", remote, got)
		}
	}
}

// TestDirectDecideEveryReason prüft: Jeder Grund wird genau von der passenden
// Bedingung ausgelöst; eine noch offene Bedingung ergibt directPending.
func TestDirectDecideEveryReason(t *testing.T) {
	old := func(v [3]int) func(f *directFacts) {
		return func(f *directFacts) { f.sourceProbe.rsync = v }
	}
	cases := []struct {
		name   string
		remote bool
		mut    func(f *directFacts)
		want   directReason
	}{
		{"Quelle Lokaler PC", true, func(f *directFacts) { f.sourceServer = false }, directNoServer},
		{"Ziel Lokaler PC", true, func(f *directFacts) { f.targetServer = false }, directNoServer},
		{"Lokaler PC, gleiches Konto", false, func(f *directFacts) { f.targetServer = false }, directNoServer},
		{"Exec hing schon", true, func(f *directFacts) { f.execOff = true }, directExecOff},
		{"Exec hing schon, gleiches Konto", false, func(f *directFacts) { f.execOff = true }, directExecOff},
		{"keine Schlüsseldatei", true, func(f *directFacts) { f.targetKey = checkFailed }, directNoTargetKey},
		{"Schlüsseldatei offen", true, func(f *directFacts) { f.targetKey = checkPending }, directPending},
		{"kein known_hosts-Eintrag", true, func(f *directFacts) { f.knownHosts = checkFailed }, directKnownHosts},
		{"known_hosts offen", true, func(f *directFacts) { f.knownHosts = checkPending }, directPending},
		{"ssh_config-Werte untauglich", true, func(f *directFacts) { f.targetConfig = checkFailed }, directBadConfig},
		{"ssh_config-Werte offen", true, func(f *directFacts) { f.targetConfig = checkPending }, directPending},
		{"Prüfung Server 2 offen", true, func(f *directFacts) { f.targetProbe = nil }, directPending},
		{"Server 2 kein Linux", true, func(f *directFacts) { f.targetProbe.linux = false }, directNoExec},
		{"Server 2 rsync 3.0.9", true, func(f *directFacts) { f.targetProbe.rsync = [3]int{3, 0, 9} }, directRsyncTarget},
		{"Server 2 ohne rsync", true, func(f *directFacts) { f.targetProbe.rsync = [3]int{} }, directRsyncTarget},
		{"zweite Verbindung gescheitert", true, func(f *directFacts) { f.sourceConnect = checkFailed }, directConnectFailed},
		{"zweite Verbindung offen", true, func(f *directFacts) { f.sourceConnect = checkPending }, directPending},
		{"Prüfung Server 1 offen", true, func(f *directFacts) { f.sourceProbe = nil }, directPending},
		{"Prüfung Server 1 offen, gleiches Konto", false, func(f *directFacts) { f.sourceProbe = nil }, directPending},
		{"Server 1 kein Linux", true, func(f *directFacts) { f.sourceProbe.linux = false }, directNoExec},
		{"Server 1 kein Linux, gleiches Konto", false, func(f *directFacts) { f.sourceProbe.linux = false }, directNoExec},
		{"Server 1 rsync 3.0.9", true, old([3]int{3, 0, 9}), directRsyncSource},
		{"Server 1 ohne rsync", true, old([3]int{}), directRsyncSource},
		{"Server 1 ohne rsync, gleiches Konto", false, old([3]int{}), directRsyncSource},
		{"Server 1 OpenSSH 8.8", true, func(f *directFacts) { f.sourceProbe.ssh = [2]int{8, 8} }, directOpenSSHOld},
		{"Server 1 ohne ssh", true, func(f *directFacts) { f.sourceProbe.ssh = [2]int{} }, directOpenSSHOld},
		{"Server 1 OpenSSH 7.99", true, func(f *directFacts) { f.sourceProbe.ssh = [2]int{7, 99} }, directOpenSSHOld},
		{"KILL unsicher", true, func(f *directFacts) { f.killProbe = checkFailed }, directKillUnsafe},
		{"KILL-Prüfung offen", true, func(f *directFacts) { f.killProbe = checkPending }, directPending},
		{"KILL unsicher, gleiches Konto", false, func(f *directFacts) { f.killProbe = checkFailed }, directKillUnsafe},
		{"Auftragsordner gescheitert", true, func(f *directFacts) { f.jobDir = checkFailed }, directJobDirFailed},
		{"Auftragsordner offen", true, func(f *directFacts) { f.jobDir = checkPending }, directPending},
		{"Weiterleitung abgelehnt", true, func(f *directFacts) { f.forward = checkFailed }, directForwardDenied},
		{"Weiterleitung offen", true, func(f *directFacts) { f.forward = checkPending }, directPending},
		{"Server 1 erreicht Server 2 nicht", true, func(f *directFacts) { f.reach = checkFailed }, directProbeFailed},
		{"Zielverzeichnis nicht sichtbar, gleiches Konto", false, func(f *directFacts) { f.reach = checkFailed }, directProbeFailed},
		{"Erreichbarkeit offen", true, func(f *directFacts) { f.reach = checkPending }, directPending},
		{"Nutzer wählt über diesen PC", true, func(f *directFacts) { f.declined = true }, directUserChoice},
		{"Nutzer wählt über diesen PC, gleiches Konto", false, func(f *directFacts) { f.declined = true }, directUserChoice},
		// Gleiches Konto: Ziel- und ssh-Bedingungen spielen keine Rolle
		{"gleiches Konto ignoriert Schlüsseldatei", false, func(f *directFacts) { f.targetKey = checkFailed }, directOK},
		{"gleiches Konto ignoriert known_hosts", false, func(f *directFacts) { f.knownHosts = checkFailed }, directOK},
		{"gleiches Konto ignoriert Weiterleitung", false, func(f *directFacts) { f.forward = checkFailed }, directOK},
		{"gleiches Konto ignoriert zweite Verbindung", false, func(f *directFacts) { f.sourceConnect = checkFailed }, directOK},
		{"gleiches Konto ignoriert OpenSSH", false, func(f *directFacts) { f.sourceProbe.ssh = [2]int{8, 0} }, directOK},
		{"gleiches Konto ignoriert Prüfung Server 2", false, func(f *directFacts) { f.targetProbe = &directProbe{} }, directOK},
	}
	for _, tc := range cases {
		f := dxOKFacts(tc.remote)
		tc.mut(&f)
		if got := decideDirect(f); got != tc.want {
			t.Errorf("%s: %v, erwartet %v", tc.name, got, tc.want)
		}
	}
}

// TestDirectDecideVersionBoundaries prüft die Grenzen genau: rsync ab 3.1.0,
// OpenSSH ab 8.9 (Zahlen werden numerisch verglichen: 8.10 ist neuer als 8.9,
// 3.10 neuer als 3.9).
func TestDirectDecideVersionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		rsync [3]int
		want  directReason
	}{
		{[3]int{3, 1, 0}, directOK}, {[3]int{3, 0, 99}, directRsyncSource}, {[3]int{2, 9, 9}, directRsyncSource},
		{[3]int{3, 10, 0}, directOK}, {[3]int{4, 0, 0}, directOK}, {[3]int{3, 4, 0}, directOK}, {[3]int{0, 0, 1}, directRsyncSource},
	} {
		f := dxOKFacts(true)
		f.sourceProbe.rsync = tc.rsync
		if got := decideDirect(f); got != tc.want {
			t.Errorf("Server 1 rsync %v: %v, erwartet %v", tc.rsync, got, tc.want)
		}
		f = dxOKFacts(true)
		f.targetProbe.rsync = tc.rsync
		want := tc.want
		if want == directRsyncSource {
			want = directRsyncTarget
		}
		if got := decideDirect(f); got != want {
			t.Errorf("Server 2 rsync %v: %v, erwartet %v", tc.rsync, got, want)
		}
	}
	for _, tc := range []struct {
		ssh  [2]int
		want directReason
	}{
		{[2]int{8, 9}, directOK}, {[2]int{8, 8}, directOpenSSHOld}, {[2]int{8, 10}, directOK}, {[2]int{8, 99}, directOK},
		{[2]int{9, 0}, directOK}, {[2]int{10, 2}, directOK}, {[2]int{7, 99}, directOpenSSHOld}, {[2]int{8, 0}, directOpenSSHOld},
		{[2]int{0, 0}, directOpenSSHOld}, {[2]int{0, 99}, directOK},
	} {
		f := dxOKFacts(true)
		f.sourceProbe.ssh = tc.ssh
		got := decideDirect(f)
		if tc.ssh == [2]int{0, 99} {
			// 0.99 gibt es nicht: nur Mindestvergleich - "alles 0" fehlt, 0.99 ist nicht 0
			if got != directOpenSSHOld {
				t.Errorf("OpenSSH 0.99: %v, erwartet directOpenSSHOld", got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("OpenSSH %v: %v, erwartet %v", tc.ssh, got, tc.want)
		}
	}
}

// TestDirectDecideOrder prüft die feste Reihenfolge: Der ERSTE Grund gewinnt,
// auch wenn spätere Bedingungen ebenfalls scheitern; eine offene Bedingung
// davor hält die Entscheidung auf directPending, auch wenn danach etwas
// scheitert. Wichtig: ExecOff vor Rsync vor OpenSSH < 8.9.
func TestDirectDecideOrder(t *testing.T) {
	type mut = func(f *directFacts)
	execOff := func(f *directFacts) { f.execOff = true }
	rsyncSrc := func(f *directFacts) { f.sourceProbe.rsync = [3]int{3, 0, 0} }
	rsyncDst := func(f *directFacts) { f.targetProbe.rsync = [3]int{3, 0, 0} }
	sshOld := func(f *directFacts) { f.sourceProbe.ssh = [2]int{8, 8} }
	noKey := func(f *directFacts) { f.targetKey = checkFailed }
	kill := func(f *directFacts) { f.killProbe = checkFailed }
	jobDir := func(f *directFacts) { f.jobDir = checkFailed }
	forward := func(f *directFacts) { f.forward = checkFailed }
	reach := func(f *directFacts) { f.reach = checkFailed }
	decl := func(f *directFacts) { f.declined = true }
	lokal := func(f *directFacts) { f.sourceServer = false }
	cases := []struct {
		name string
		muts []mut
		want directReason
	}{
		{"Lokaler PC vor Exec", []mut{lokal, execOff, rsyncSrc}, directNoServer},
		{"Exec aus vor rsync und OpenSSH", []mut{sshOld, rsyncSrc, execOff}, directExecOff},
		{"Exec aus vor Schlüsseldatei", []mut{noKey, execOff}, directExecOff},
		{"rsync Server 1 vor OpenSSH", []mut{sshOld, rsyncSrc}, directRsyncSource},
		{"rsync Server 2 vor rsync Server 1", []mut{rsyncSrc, rsyncDst}, directRsyncTarget},
		{"Schlüsseldatei vor rsync", []mut{rsyncSrc, noKey}, directNoTargetKey},
		{"OpenSSH vor KILL", []mut{kill, sshOld}, directOpenSSHOld},
		{"KILL vor Auftragsordner", []mut{jobDir, kill}, directKillUnsafe},
		{"Auftragsordner vor Weiterleitung", []mut{forward, jobDir}, directJobDirFailed},
		{"Weiterleitung vor Erreichbarkeit", []mut{reach, forward}, directForwardDenied},
		{"Erreichbarkeit vor Nutzerwahl", []mut{decl, reach}, directProbeFailed},
		{"alles scheitert: Lokaler PC", []mut{decl, reach, forward, jobDir, kill, sshOld, rsyncSrc, rsyncDst, noKey, execOff, lokal}, directNoServer},
	}
	for _, tc := range cases {
		f := dxOKFacts(true)
		for _, m := range tc.muts {
			m(&f)
		}
		if got := decideDirect(f); got != tc.want {
			t.Errorf("%s: %v, erwartet %v", tc.name, got, tc.want)
		}
	}
	// Offen davor hält die Entscheidung auf "offen", auch wenn danach etwas scheitert
	f := dxOKFacts(true)
	f.targetKey = checkPending
	kill(&f)
	reach(&f)
	if got := decideDirect(f); got != directPending {
		t.Errorf("offene Schlüsseldatei + spätere Fehler: %v, erwartet directPending", got)
	}
	// Ein früher Fehler gewinnt gegen späteres "offen"
	f = dxOKFacts(true)
	noKey(&f)
	f.targetProbe, f.sourceProbe = nil, nil
	f.killProbe, f.jobDir, f.forward, f.reach = checkPending, checkPending, checkPending, checkPending
	if got := decideDirect(f); got != directNoTargetKey {
		t.Errorf("früher Fehler + spätere offene Prüfungen: %v, erwartet directNoTargetKey", got)
	}
	// Ganz am Anfang (nichts geprüft, zwei Server) ist alles offen
	if got := decideDirect(directFacts{sourceServer: true, targetServer: true}); got != directPending {
		t.Errorf("frische Bedingungen: %v, erwartet directPending", got)
	}
	// Die Nutzerwahl zählt erst, wenn alles andere erfüllt ist (nie früher "offen" verdecken)
	f = dxOKFacts(true)
	f.declined = true
	f.reach = checkPending
	if got := decideDirect(f); got != directPending {
		t.Errorf("Nutzerwahl bei offener Erreichbarkeit: %v, erwartet directPending", got)
	}
}

// TestDirectStaticFacts prüft staticDirectFacts: Lokaler PC, Nicht-Exec-Dateisystem,
// abgeschalteter Direktweg und Exec-hing-schon werden ohne Server-Anfrage erkannt;
// sonst bleibt die Entscheidung offen.
func TestDirectStaticFacts(t *testing.T) {
	fx := newDXFixture()
	srv := func() *dxServer { return newDXServer(newMemFS("/home/a"), nil) }
	local := &localFS{home: "/"}
	cases := []struct {
		name string
		in   directInput
		want directReason
	}{
		{"zwei Server", directInput{src: srv(), dst: srv()}, directPending},
		{"zwei Server, gleiches Konto", directInput{src: srv(), dst: srv(), sameAccount: true}, directPending},
		{"Quelle Lokaler PC", directInput{src: local, dst: srv()}, directNoServer},
		{"Ziel Lokaler PC", directInput{src: srv(), dst: local}, directNoServer},
		{"Quelle ohne Exec (memFS)", directInput{src: fx.srcMem, dst: srv()}, directNoServer},
		{"Ziel ohne Exec (memFS)", directInput{src: srv(), dst: fx.dstMem}, directNoServer},
		{"Exec hing auf der Quelle", directInput{src: func() remoteFS { s := srv(); s.execOff = true; return s }(), dst: srv()}, directExecOff},
		{"Exec hing auf dem Ziel", directInput{src: srv(), dst: func() remoteFS { s := srv(); s.execOff = true; return s }()}, directExecOff},
	}
	for _, tc := range cases {
		if got := decideDirect(staticDirectFacts(tc.in)); got != tc.want {
			t.Errorf("%s: %v, erwartet %v", tc.name, got, tc.want)
		}
	}
	// Ganz ausgeschaltet
	old := directEnabled
	directEnabled = false
	defer func() { directEnabled = old }()
	if got := decideDirect(staticDirectFacts(directInput{src: srv(), dst: srv()})); got != directNoServer {
		t.Errorf("directEnabled=false: %v, erwartet directNoServer", got)
	}
}

// TestDirectReasonTexts prüft: Jeder Grund hat genau eine Logzeile (nicht
// leer, ohne Zeilenumbruch, voneinander verschieden), und der kurze Grund für
// Fortschritt und Ergebnis erscheint nur dort, wo er nützt. Build 95:
// directBelowThreshold („unter der Schwelle“) hat eine eigene Logzeile, wird
// aber nie angezeigt - kleine Kopien sollen nicht stören.
func TestDirectReasonTexts(t *testing.T) {
	all := []directReason{directOK, directPending, directNoServer, directExecOff, directNoExec, directRsyncSource,
		directRsyncTarget, directOpenSSHOld, directNoTargetKey, directKnownHosts, directBadConfig, directConnectFailed,
		directKillUnsafe, directJobDirFailed, directForwardDenied, directProbeFailed, directTimeout, directAborted,
		directUserChoice, directGuardFailed, directTargetPattern, directBelowThreshold}
	seen := map[string]directReason{}
	for _, r := range all {
		line := directReasonLog(r)
		if line == "" || strings.ContainsAny(line, "\r\n") {
			t.Errorf("Grund %d: Logzeile %q unbrauchbar", r, line)
		}
		if other, dup := seen[line]; dup {
			t.Errorf("Gründe %d und %d haben dieselbe Logzeile %q", r, other, line)
		}
		seen[line] = r
	}
	if line := directReasonLog(directReason(9999)); line == "" || strings.ContainsAny(line, "\r\n") {
		t.Errorf("unbekannter Grund: %q", line)
	}
	// Anzeigbare Gründe haben einen Text, die übrigen nicht
	for _, r := range all {
		_, show := directReasonText(r)
		wantHidden := r == directOK || r == directPending || r == directNoServer || r == directAborted || r == directBelowThreshold
		if show == wantHidden {
			t.Errorf("Grund %d: Anzeige = %v, erwartet %v", r, show, !wantHidden)
		}
	}
	// Unbekannte Gründe werden angezeigt (allgemeiner Text), nie verschluckt
	if key, ok := directReasonText(directReason(9999)); !ok || key != txtFMDirectWhyOther {
		t.Errorf("unbekannter Grund: %q, %v", key, ok)
	}
	// Texte zu den Gruppen
	for r, want := range map[directReason]textKey{
		directExecOff: txtFMDirectWhyExec, directNoExec: txtFMDirectWhyExec,
		directRsyncSource: txtFMDirectWhyRsync, directRsyncTarget: txtFMDirectWhyRsync,
		directOpenSSHOld: txtFMDirectWhySSH, directNoTargetKey: txtFMDirectWhyKey, directKnownHosts: txtFMDirectWhyKnownHosts,
		directConnectFailed: txtFMDirectWhyConnect, directKillUnsafe: txtFMDirectWhyKill, directForwardDenied: txtFMDirectWhyForward,
		directProbeFailed: txtFMDirectWhyProbe, directTimeout: txtFMDirectWhyTimeout, directUserChoice: txtFMDirectWhyChoice,
		directBadConfig: txtFMDirectWhyOther, directJobDirFailed: txtFMDirectWhyOther, directGuardFailed: txtFMDirectWhyOther,
		directTargetPattern: txtFMDirectWhyPattern,
	} {
		if key, ok := directReasonText(r); !ok || key != want {
			t.Errorf("Grund %d: Text %q (%v), erwartet %q", r, key, ok, want)
		}
	}
}

// ---------------------------------------------------------------------------
// TF4.2 Prüfausgaben und Versionen
// ---------------------------------------------------------------------------

// TestDirectVersionAtLeast prüft den Versionsvergleich: komponentenweise,
// fehlende Teile zählen 0, "alles 0" bedeutet "fehlt" und ist nie genug.
func TestDirectVersionAtLeast(t *testing.T) {
	cases := []struct {
		have []int
		want []int
		ok   bool
	}{
		{[]int{3, 4, 0}, []int{3, 1, 0}, true},
		{[]int{3, 1, 0}, []int{3, 1, 0}, true},
		{[]int{3, 0, 9}, []int{3, 1, 0}, false},
		{[]int{3, 10, 0}, []int{3, 9, 9}, true},
		{[]int{8, 10}, []int{8, 9}, true},
		{[]int{8, 8}, []int{8, 9}, false},
		{[]int{8}, []int{8, 9}, false},
		{[]int{9}, []int{8, 9}, true},
		{[]int{10, 2}, []int{8, 9}, true},
		{[]int{2, 99, 99}, []int{3, 1, 0}, false},
		{[]int{0, 0, 0}, []int{0, 0, 0}, false},
		{[]int{0, 0}, []int{8, 9}, false},
		{nil, []int{3, 1, 0}, false},
		{[]int{}, []int{1}, false},
		{[]int{1}, nil, true},
		{[]int{0, 0, 1}, []int{0, 0, 1}, true},
	}
	for _, tc := range cases {
		if got := versionAtLeast(tc.have, tc.want...); got != tc.ok {
			t.Errorf("versionAtLeast(%v, %v) = %v, erwartet %v", tc.have, tc.want, got, tc.ok)
		}
	}
}

// TestDirectParseProbe prüft die Auswertung der Antwort der Prüfbefehle:
// echte Ausgaben, BusyBox, fehlendes rsync, fremde Systeme und Müll.
func TestDirectParseProbe(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want directProbe
	}{
		{"Ubuntu 24.04", "Linux\nrsync  version 3.2.7  protocol version 31\nCopyright (C) 1996-2022 by Andrew Tridgell\nOpenSSH_9.6p1 Ubuntu-3ubuntu13.5, OpenSSL 3.0.13 30 Jan 2024\n",
			directProbe{linux: true, rsync: [3]int{3, 2, 7}, ssh: [2]int{9, 6}}},
		{"rsync 3.4.0", "Linux\nrsync  version 3.4.0  protocol version 32\n", directProbe{linux: true, rsync: [3]int{3, 4, 0}}},
		{"rsync 3.3.9", "Linux\nrsync  version 3.3.9  protocol version 32\n", directProbe{linux: true, rsync: [3]int{3, 3, 9}}},
		{"rsync 3.1.0", "Linux\nrsync  version 3.1.0  protocol version 31\n", directProbe{linux: true, rsync: [3]int{3, 1, 0}}},
		{"rsync 3.0.9", "Linux\nrsync  version 3.0.9  protocol version 30\n", directProbe{linux: true, rsync: [3]int{3, 0, 9}}},
		{"rsync mit v davor", "Linux\nrsync  version v3.2.7  protocol version 31\n", directProbe{linux: true, rsync: [3]int{3, 2, 7}}},
		{"rsync Vorabversion", "Linux\nrsync  version 3.4.1pre1  protocol version 32\n", directProbe{linux: true, rsync: [3]int{3, 4, 1}}},
		{"OpenSSH 8.8", "Linux\nOpenSSH_8.8p1, OpenSSL 1.1.1k  FIPS 25 Mar 2021\n", directProbe{linux: true, ssh: [2]int{8, 8}}},
		{"OpenSSH 8.9", "Linux\nOpenSSH_8.9p1 Ubuntu-3ubuntu0.10, OpenSSL 3.0.2 15 Mar 2022\n", directProbe{linux: true, ssh: [2]int{8, 9}}},
		{"OpenSSH 10.2", "Linux\nOpenSSH_10.2p1 Ubuntu-2ubuntu3.8, OpenSSL 3.5.5 27 Jan 2026\n", directProbe{linux: true, ssh: [2]int{10, 2}}},
		{"OpenSSH 8.10", "Linux\nOpenSSH_8.10p1\n", directProbe{linux: true, ssh: [2]int{8, 10}}},
		{"BusyBox ohne rsync und ssh", "Linux\n", directProbe{linux: true}},
		{"Dropbear (ssh -V ohne OpenSSH)", "Linux\nDropbear v2022.83\n", directProbe{linux: true}},
		{"nur ssh, kein rsync", "Linux\nOpenSSH_9.2p1 Debian-2+deb12u3, OpenSSL 3.0.15 3 Sep 2024\n", directProbe{linux: true, ssh: [2]int{9, 2}}},
		{"nur rsync, kein ssh", "Linux\nrsync  version 3.2.7  protocol version 31\n", directProbe{linux: true, rsync: [3]int{3, 2, 7}}},
		{"CRLF", "Linux\r\nrsync  version 3.2.7  protocol version 31\r\nOpenSSH_9.6p1\r\n", directProbe{linux: true, rsync: [3]int{3, 2, 7}, ssh: [2]int{9, 6}}},
		{"Darwin", "Darwin\nrsync  version 2.6.9  protocol version 29\n", directProbe{}},
		{"FreeBSD", "FreeBSD\nrsync  version 3.2.7  protocol version 31\n", directProbe{}},
		{"linux klein geschrieben", "linux\nrsync  version 3.2.7  protocol version 31\n", directProbe{}},
		{"Linux mit Leerzeichen", "Linux \nrsync  version 3.2.7  protocol version 31\n", directProbe{}},
		{"Linux nicht in der ersten Zeile", "Willkommen!\nLinux\nrsync  version 3.2.7  protocol version 31\n", directProbe{}},
		{"leer", "", directProbe{}},
		{"nur Zeilenumbruch", "\n", directProbe{}},
		{"Binärmüll", "\x00\xff\xfe\x01\x02Linux\n\x1b[31m", directProbe{}},
		{"Müll nach Linux", "Linux\n\x00\x01\x02\xff\xfe\nrsync\nrsync version\nrsync  version\nOpenSSH_\nOpenSSH_x.y\n", directProbe{linux: true}},
		{"rsync version ohne Zahl", "Linux\nrsync  version x.y.z  protocol version 31\n", directProbe{linux: true}},
		{"rsync version 7-stellig", "Linux\nrsync  version 3.1234567.0  protocol version 31\n", directProbe{linux: true, rsync: [3]int{3, 0, 0}}},
		{"OpenSSH 7-stellig", "Linux\nOpenSSH_1234567.1\n", directProbe{linux: true}},
		{"OpenSSH nur Hauptversion", "Linux\nOpenSSH_9\n", directProbe{linux: true, ssh: [2]int{9, 0}}},
		{"erste rsync-Zeile gewinnt", "Linux\nrsync  version 3.0.0  protocol version 30\nrsync  version 9.9.9  protocol version 99\n", directProbe{linux: true, rsync: [3]int{3, 0, 0}}},
		{"erste OpenSSH-Zeile gewinnt", "Linux\nOpenSSH_8.0p1\nOpenSSH_9.9p1\n", directProbe{linux: true, ssh: [2]int{8, 0}}},
		{"OpenSSH nicht am Zeilenanfang", "Linux\n OpenSSH_9.6p1\n", directProbe{linux: true}},
		{"Zeile rsync am Zeilenanfang fremd", "Linux\nxrsync  version 3.2.7\n", directProbe{linux: true}},
	}
	for _, tc := range cases {
		if got := parseDirectProbe(tc.out); got != tc.want {
			t.Errorf("%s: %+v, erwartet %+v", tc.name, got, tc.want)
		}
	}
	// Riesige Ausgabe (1 MiB Zeilen) bleibt harmlos und schnell
	big := "Linux\n" + strings.Repeat("rsync  version\n", 70000) + "rsync  version 3.2.7  protocol version 31\n"
	start := time.Now()
	got := parseDirectProbe(big)
	if !got.linux || got.rsync != [3]int{3, 2, 7} {
		t.Errorf("riesige Ausgabe: %+v", got)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("riesige Ausgabe dauerte %v", time.Since(start))
	}
	// Eine einzige 1-MiB-Zeile ohne Zeilenumbruch
	if got := parseDirectProbe("Linux\n" + strings.Repeat("x", 1<<20)); !got.linux || got.rsync != ([3]int{}) {
		t.Errorf("lange Zeile: %+v", got)
	}
}

// TestDirectParseVersionNumbers prüft die Zahlenleser einzeln.
func TestDirectParseVersionNumbers(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want []int
	}{
		{"3.2.7", 3, []int{3, 2, 7}},
		{"3.2.7.1", 3, []int{3, 2, 7}},
		{"9.6p1, OpenSSL", 2, []int{9, 6}},
		{"8.8", 2, []int{8, 8}},
		{"10.2p1", 2, []int{10, 2}},
		{"3.", 3, []int{3}},
		{"3..1", 3, []int{3}},
		{".3", 3, nil},
		{"", 3, nil},
		{"abc", 3, nil},
		{"999999.1", 2, []int{999999, 1}},
		{"1234567.1", 2, nil},
		{"3.1234567", 2, []int{3}},
		{"007.08", 2, []int{7, 8}},
		{"-3.2", 2, nil},
		{"3.2", 0, nil},
	}
	for _, tc := range cases {
		if got := parseVersionNumbers(tc.in, tc.n); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseVersionNumbers(%q, %d) = %v, erwartet %v", tc.in, tc.n, got, tc.want)
		}
	}
	for _, tc := range []struct {
		in   []int
		want string
	}{{[]int{3, 2, 7}, "3.2.7"}, {[]int{8, 9}, "8.9"}, {nil, ""}, {[]int{10}, "10"}} {
		if got := formatVersion(tc.in); got != tc.want {
			t.Errorf("formatVersion(%v) = %q", tc.in, got)
		}
	}
}

// ---------------------------------------------------------------------------
// TF4.3 Werte für ssh_config und Befehle
// ---------------------------------------------------------------------------

// TestDirectValidJobDir prüft den Pfad des Auftragsordners: nur sichere
// Zeichen (weder Shell noch rsync "-e" noch ssh_config deuten sie um).
func TestDirectValidJobDir(t *testing.T) {
	good := "/home/u/.ssh-easy-xfer-0123456789abcdef"
	long := "/" + strings.Repeat("a", 1023)
	cases := []struct {
		name string
		p    string
		ok   bool
	}{
		{"üblicher Ordner", good, true},
		{"Home mit Punkt, Plus, At, Komma", "/home/a.b+c@d,e/x", true},
		{"Unterstrich", "/srv/my_home/.ssh-easy-xfer-0123456789abcdef", true},
		{"genau 1024 Bytes", long, true},
		{"1025 Bytes", long + "a", false},
		{"leer", "", false},
		{"Wurzel", "/", false},
		{"relativ", "home/u/x", false},
		{"Punkt-Anfang relativ", "./x", false},
		{"Schrägstrich am Ende", "/home/u/", false},
		{"doppelter Schrägstrich", "/home//u", false},
		{"..", "/home/../etc", false},
		{".", "/home/./u", false},
		{"Leerzeichen", "/home/my user/x", false},
		{"Tabulator", "/home/u\t/x", false},
		{"Zeilenumbruch", "/home/u\n/x", false},
		{"Wagenrücklauf", "/home/u\r/x", false},
		{"NUL", "/home/u\x00/x", false},
		{"Escape", "/home/u\x1b[31m/x", false},
		{"einfaches Anführungszeichen", "/home/u'x", false},
		{"doppeltes Anführungszeichen", "/home/u\"x", false},
		{"Dollar", "/home/$HOME/x", false},
		{"Gegenstrich", "/home/u\\x", false},
		{"Semikolon", "/home/u;x", false},
		{"Stern", "/home/*/x", false},
		{"Fragezeichen", "/home/u?/x", false},
		{"Tilde", "/home/~u/x", false},
		{"Prozent (ssh_config-Platzhalter)", "/home/%h/x", false},
		{"Raute (ssh_config-Kommentar)", "/home/u#x", false},
		{"Gleichheitszeichen", "/home/u=x", false},
		{"Klammer", "/home/(u)/x", false},
		{"Umlaut", "/home/jürgen/x", false},
		{"CJK", "/home/" + dxRunes(0x6f22, 0x5b57) + "/x", false},
		{"Rechts-nach-links-Überschreibung", "/home/u" + dxRunes(0x202e) + "/x", false},
		{"Nullbreiten-Leerzeichen", "/home/u" + dxRunes(0x200b) + "/x", false},
		{"Bestandteil beginnt mit Minus", "/home/-x/y", false},
		{"erster Bestandteil mit Minus", "/-rf", false},
		{"letzter Bestandteil mit Minus", "/home/u/-oProxyCommand=x", false},
		{"Minus mitten im Namen", "/home/a-b/c-d", true},
		{"Minus am Ende", "/home/a-/c", true},
	}
	for _, tc := range cases {
		if got := validDirectJobDir(tc.p); got != tc.ok {
			t.Errorf("%s: validDirectJobDir(%q) = %v, erwartet %v", tc.name, tc.p, got, tc.ok)
		}
	}
}

// TestDirectValidHostAndUser prüft Host und Benutzer für die ssh_config.
func TestDirectValidHostAndUser(t *testing.T) {
	hosts := []struct {
		h  string
		ok bool
	}{
		{"example.com", true}, {"srv-1.example.com", true}, {"10.0.0.2", true}, {"::1", true}, {"fe80::1", true},
		{"2001:db8::ff00:42:8329", true}, {"srv_1.local", true}, {"a", true}, {"A-B.c", true},
		{strings.Repeat("a", 253), true}, {strings.Repeat("a", 254), false},
		{"", false}, {"-oProxyCommand=x", false}, {"-x", false},
		{"a b", false}, {"a\tb", false}, {"a\nb", false}, {"a\rb", false}, {"a\x00b", false}, {"a\x1bb", false},
		{"a%hb", false}, {"a\"b", false}, {"a'b", false}, {"a;b", false}, {"a,b", false}, {"a=b", false}, {"a#b", false},
		{"a/b", false}, {"a\\b", false}, {"[::1]", false}, {"a@b", false}, {"a$b", false}, {"a`b", false}, {"a|b", false},
		{"jürgen.de", false}, {"a" + dxRunes(0x202e) + "b", false}, {dxRunes(0x6f22, 0x5b57) + ".jp", false},
		{"host\u00a0name", false},
	}
	for _, tc := range hosts {
		if got := validDirectHost(tc.h); got != tc.ok {
			t.Errorf("validDirectHost(%q) = %v, erwartet %v", tc.h, got, tc.ok)
		}
	}
	users := []struct {
		u  string
		ok bool
	}{
		{"root", true}, {"bob", true}, {"a.b_c-d", true}, {"User1", true}, {strings.Repeat("a", 64), true}, {strings.Repeat("a", 65), false},
		{"", false}, {"-x", false}, {"-oProxyCommand=x", false}, {"a b", false}, {"a\nb", false}, {"a\x00b", false},
		{"a@b", false}, {"a:b", false}, {"a;b", false}, {"a%ub", false}, {"a\"b", false}, {"a'b", false}, {"a/b", false},
		{"jürgen", false}, {"a" + dxRunes(0x202e) + "b", false}, {"a$b", false}, {"a`b", false}, {"a#b", false},
	}
	for _, tc := range users {
		if got := validDirectUser(tc.u); got != tc.ok {
			t.Errorf("validDirectUser(%q) = %v, erwartet %v", tc.u, got, tc.ok)
		}
	}
}

// dxJobDir ist ein gültiger Auftragsordner für die Tests der ssh_config.
const dxJobDir = "/home/u/.ssh-easy-xfer-0123456789abcdef"

// TestDirectBuildSSHConfig prüft die ssh_config des Auftrags: strenge
// Host-Key-Prüfung, nur der Agent-Schlüssel, nichts außerhalb des
// Auftragsordners, keine Weiterleitungen und keine Hintertüren.
func TestDirectBuildSSHConfig(t *testing.T) {
	data, err := buildDirectSSHConfig(dxJobDir, "srv2.example.com", 2222, "bob")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if !strings.HasSuffix(text, "\n") || lines[0] != "Host ssh-easy-target" {
		t.Fatalf("Aufbau: %q", text)
	}
	opts := map[string]string{}
	for i, line := range lines[1:] {
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") {
			t.Errorf("Zeile %d nicht genau zwei Leerzeichen eingerückt: %q", i+2, line)
		}
		key, val, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || val == "" {
			t.Errorf("Zeile %q ohne Wert", line)
			continue
		}
		if _, dup := opts[key]; dup {
			t.Errorf("Option %s doppelt (ssh nimmt den ersten Wert)", key)
		}
		opts[key] = val
		if strings.ContainsAny(line, "%\t\r\x00\x1b") {
			t.Errorf("Zeile mit Platzhalter oder Steuerzeichen: %q", line)
		}
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, "/") && field != "/dev/null" && !strings.HasPrefix(field, dxJobDir+"/") {
				t.Errorf("Pfad außerhalb des Auftragsordners: %q", line)
			}
		}
	}
	want := map[string]string{
		"HostName": "srv2.example.com", "Port": "2222", "User": "bob", "HostKeyAlias": "ssh-easy-target",
		"StrictHostKeyChecking": "yes", "UserKnownHostsFile": dxJobDir + "/known_hosts", "GlobalKnownHostsFile": "/dev/null",
		"UpdateHostKeys": "no", "VerifyHostKeyDNS": "no", "BatchMode": "yes", "PreferredAuthentications": "publickey",
		"PubkeyAuthentication": "yes", "PasswordAuthentication": "no", "KbdInteractiveAuthentication": "no",
		"HostbasedAuthentication": "no", "IdentitiesOnly": "yes", "IdentityFile": dxJobDir + "/target.pub",
		"ForwardAgent": "no", "ForwardX11": "no", "ClearAllForwardings": "yes", "ProxyCommand": "none", "ProxyJump": "none",
		"ControlMaster": "no", "ControlPath": "none", "PermitLocalCommand": "no", "RequestTTY": "no",
	}
	for k, v := range want {
		if opts[k] != v {
			t.Errorf("%s = %q, erwartet %q", k, opts[k], v)
		}
	}
	// Verbotene Optionen und Werte
	for _, bad := range []string{"Include", "Match", "LocalCommand", "RemoteCommand", "ProxyUseFdpass", "SendEnv", "SetEnv", "KnownHostsCommand", "PKCS11Provider", "SecurityKeyProvider", "CertificateFile", "IdentityAgent"} {
		if _, ok := opts[bad]; ok {
			t.Errorf("verbotene Option %s in der ssh_config", bad)
		}
	}
	for _, bad := range []string{"StrictHostKeyChecking no", "StrictHostKeyChecking accept-new", "StrictHostKeyChecking ask", "IdentitiesOnly no", "ForwardAgent yes", "UserKnownHostsFile /dev/null", "UserKnownHostsFile none", "PasswordAuthentication yes"} {
		if strings.Contains(text, bad) {
			t.Errorf("unsichere Zeile %q", bad)
		}
	}
	if strings.Count(text, "Host ") != 1 {
		t.Errorf("mehr als ein Host-Block: %q", text)
	}
	// Grenzen des Ports
	for _, p := range []int{1, 22, 65535} {
		if _, err := buildDirectSSHConfig(dxJobDir, "h", p, "u"); err != nil {
			t.Errorf("Port %d: %v", p, err)
		}
	}
}

// TestDirectBuildSSHConfigRejects prüft: Ungeeignete Werte ergeben
// errDirectConfig und KEINE Daten (keine halbe Datei).
func TestDirectBuildSSHConfigRejects(t *testing.T) {
	cases := []struct {
		name       string
		job, host  string
		port       int
		user       string
		wantFailed bool
	}{
		{"Host mit Leerzeichen", dxJobDir, "a b", 22, "u", true},
		{"Host mit Zeilenumbruch (Optionsinjektion)", dxJobDir, "h\n  ProxyCommand /bin/evil", 22, "u", true},
		{"Host mit Prozent", dxJobDir, "h%h", 22, "u", true},
		{"Host mit Steuerzeichen", dxJobDir, "h\x1b[0m", 22, "u", true},
		{"Host mit Minus am Anfang", dxJobDir, "-oProxyCommand=x", 22, "u", true},
		{"Host leer", dxJobDir, "", 22, "u", true},
		{"Host sehr lang", dxJobDir, strings.Repeat("a", 300), 22, "u", true},
		{"Port 0", dxJobDir, "h", 0, "u", true},
		{"Port negativ", dxJobDir, "h", -1, "u", true},
		{"Port 65536", dxJobDir, "h", 65536, "u", true},
		{"Port riesig", dxJobDir, "h", math.MaxInt32, "u", true},
		{"Benutzer mit Leerzeichen", dxJobDir, "h", 22, "a b", true},
		{"Benutzer mit Zeilenumbruch", dxJobDir, "h", 22, "u\nProxyCommand x", true},
		{"Benutzer leer", dxJobDir, "h", 22, "", true},
		{"Benutzer mit Minus am Anfang", dxJobDir, "h", 22, "-x", true},
		{"Auftragsordner mit Leerzeichen", "/home/my user/.ssh-easy-xfer-0123456789abcdef", "h", 22, "u", true},
		{"Auftragsordner relativ", ".ssh-easy-xfer-0123456789abcdef", "h", 22, "u", true},
		{"Auftragsordner leer", "", "h", 22, "u", true},
		{"alles in Ordnung", dxJobDir, "h", 22, "u", false},
	}
	for _, tc := range cases {
		data, err := buildDirectSSHConfig(tc.job, tc.host, tc.port, tc.user)
		if tc.wantFailed {
			if !errors.Is(err, errDirectConfig) || data != nil {
				t.Errorf("%s: err=%v, %d Bytes - erwartet errDirectConfig und keine Daten", tc.name, err, len(data))
			}
			continue
		}
		if err != nil || len(data) == 0 {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// TestDirectSSHConfigAcceptedByRealSSH lässt das echte ssh die Datei lesen
// (ssh -G): Alle Optionsnamen müssen bekannt sein (eine unbekannte Option
// ließe ssh mit Exit 255 enden), und die wirksamen Werte müssen den Absichten
// entsprechen. Ohne ssh übersprungen.
func TestDirectSSHConfigAcceptedByRealSSH(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("ssh nicht installiert")
	}
	data, err := buildDirectSSHConfig(dxJobDir, "10.0.0.2", 2222, "bob")
	if err != nil {
		t.Fatal(err)
	}
	cfg := path.Join(t.TempDir(), "ssh_config")
	if err := os.WriteFile(cfg, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sshBin, "-F", cfg, "-G", "ssh-easy-target").CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G lehnt die ssh_config ab: %v\n%s", err, out)
	}
	eff := map[string][]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			eff[k] = append(eff[k], v)
		}
	}
	first := func(k string) string {
		if len(eff[k]) == 0 {
			return "<fehlt>"
		}
		return eff[k][0]
	}
	for k, v := range map[string]string{
		"hostname": "10.0.0.2", "port": "2222", "user": "bob", "hostkeyalias": "ssh-easy-target",
		"identitiesonly": "yes", "stricthostkeychecking": "true", "batchmode": "yes",
		"passwordauthentication": "no", "kbdinteractiveauthentication": "no", "forwardagent": "no",
		"clearallforwardings": "yes", "permitlocalcommand": "no", "userknownhostsfile": dxJobDir + "/known_hosts",
		"globalknownhostsfile": "/dev/null", "updatehostkeys": "false", "identityfile": dxJobDir + "/target.pub",
		"pubkeyauthentication": "true", "hostbasedauthentication": "no",
	} {
		if got := first(k); got != v {
			t.Errorf("ssh -G %s = %q, erwartet %q", k, got, v)
		}
	}
	if n := len(eff["identityfile"]); n != 1 {
		t.Errorf("identityfile %d-mal: %v (Standard-Schlüssel würden zusätzlich angeboten)", n, eff["identityfile"])
	}
	if cm := first("controlmaster"); cm != "false" {
		t.Errorf("controlmaster = %q", cm)
	}
}

// TestDirectJobInput prüft stdin des rsync-Befehls: Auftragsordner, Quelle,
// Ziel, je eine Zeile - und jede Zeile nur nach Prüfung.
func TestDirectJobInput(t *testing.T) {
	got, err := directJobInput(dxJobDir, "/home/a", "/srv/b")
	if err != nil || string(got) != dxJobDir+"\n/home/a\n/srv/b\n" {
		t.Fatalf("Eingabe %q, %v", got, err)
	}
	// Leerzeichen und Umlaute im Quell- und Zielpfad sind erlaubt (Zeilen, keine Shell-Wörter)
	if got, err := directJobInput(dxJobDir, "/home/a/mein ordner", "/srv/b/Übung"); err != nil || strings.Count(string(got), "\n") != 3 {
		t.Errorf("Pfade mit Leerzeichen: %q, %v", got, err)
	}
	for _, tc := range []struct{ name, job, src, dst string }{
		{"Auftragsordner ungültig", "/home/my user/x", "/home/a", "/srv/b"},
		{"Quelle leer", dxJobDir, "", "/srv/b"},
		{"Quelle relativ", dxJobDir, "home/a", "/srv/b"},
		{"Quelle unbereinigt", dxJobDir, "/home/a/../b", "/srv/b"},
		{"Quelle mit Zeilenumbruch", dxJobDir, "/home/a\n/etc", "/srv/b"},
		{"Quelle mit NUL", dxJobDir, "/home/a\x00", "/srv/b"},
		{"Quelle mit Wagenrücklauf", dxJobDir, "/home/a\r", "/srv/b"},
		{"Ziel leer", dxJobDir, "/home/a", ""},
		{"Ziel relativ", dxJobDir, "/home/a", "srv/b"},
		{"Ziel mit Zeilenumbruch", dxJobDir, "/home/a", "/srv/b\n/etc"},
		{"Ziel mit Schrägstrich am Ende", dxJobDir, "/home/a", "/srv/b/"},
	} {
		if got, err := directJobInput(tc.job, tc.src, tc.dst); !errors.Is(err, errBulkPath) || got != nil {
			t.Errorf("%s: %q, %v - erwartet errBulkPath", tc.name, got, err)
		}
	}
}

// TestDirectCommandTexts prüft die festen Befehlstexte als Quelltext: Sie
// enthalten keine Platzhalter (kein Nutzer- und Serverdatum im Befehl), jeden
// Schutz (Kopfprüfung, -s, --from0, Rechte) und nie etwas Gefährliches.
func TestDirectCommandTexts(t *testing.T) {
	all := map[string]string{
		"Probe Server 1": directProbeSourceCommand, "Probe Server 2": directProbeTargetCommand,
		"Erreichbarkeit": directReachCommand, "rsync remote": directRsyncRemoteCommand, "rsync Server": directRsyncServerCommand,
	}
	for name, cmd := range all {
		if !strings.HasPrefix(cmd, "sh -c '") || !strings.HasSuffix(cmd, "'") {
			t.Errorf("%s: nicht als sh -c '…' gefasst (Login-Shell fish/csh): %q", name, cmd)
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(cmd, "sh -c '"), "'")
		if strings.Contains(inner, "'") {
			t.Errorf("%s: einfaches Anführungszeichen im Inneren bricht die Fassung: %q", name, cmd)
		}
		if strings.ContainsAny(cmd, "\n\r\x00%") {
			t.Errorf("%s: Steuerzeichen oder Platzhalter im Befehl", name)
		}
		if strings.Contains(cmd, "rm ") || strings.Contains(cmd, "--delete") || strings.Contains(cmd, "--remove-source-files") || strings.Contains(cmd, "--partial") || strings.Contains(cmd, " -o ") || strings.Contains(cmd, " -g ") || strings.Contains(cmd, " -D ") {
			t.Errorf("%s: gefährliche Option: %q", name, cmd)
		}
	}
	for _, name := range []string{"rsync remote", "rsync Server"} {
		cmd := all[name]
		for _, need := range []string{"IFS= read -r j || exit 90", "IFS= read -r d || exit 90", "IFS= read -r t || exit 90",
			"cd -P -- \"$d\" || exit 91", "[ \"$(pwd -P)\" = \"$d\" ] || exit 92", "-rlpt", "--from0", "--files-from=\"$j/list\"",
			"--chmod=D0700", "--no-inc-recursive", "--info=progress2,name1", "LC_ALL=C.UTF-8", "exec rsync", "--timeout=60"} {
			if !strings.Contains(cmd, need) {
				t.Errorf("%s: %q fehlt", name, need)
			}
		}
	}
	remote, server := directRsyncRemoteCommand, directRsyncServerCommand
	for _, need := range []string{" -s ", "-e \"ssh -F $j/ssh_config\"", "\"ssh-easy-target:$t/\""} {
		if !strings.Contains(remote, need) {
			t.Errorf("rsync remote: %q fehlt (-s schützt den Zielpfad vor der Shell auf Server 2)", need)
		}
	}
	for _, bad := range []string{" -s ", "ssh", "ssh-easy-target"} {
		if strings.Contains(server, bad) {
			t.Errorf("rsync Server (gleiches Konto) enthält %q: kein ssh, kein Agent", bad)
		}
	}
	if !strings.Contains(server, "\"$t/\"") {
		t.Errorf("rsync Server: Ziel \"$t/\" fehlt")
	}
	if !strings.Contains(directReachCommand, "ssh -F \"$j/ssh_config\" -G ssh-easy-target") || !strings.Contains(directReachCommand, "|| exit 94") {
		t.Errorf("Erreichbarkeit: ssh -G Vorprüfung mit Exit 94 fehlt: %q", directReachCommand)
	}
	// Die Exit-Codes der Kopfprüfung liegen im Bereich, den directNothingRan kennt
	if bulkExitInput != 90 || bulkExitChdir != 91 || bulkExitMoved != 92 || directExitConfig != 94 {
		t.Errorf("Exit-Codes %d %d %d / %d weichen von 90 91 92 / 94 ab", bulkExitInput, bulkExitChdir, bulkExitMoved, directExitConfig)
	}
}

// TestDirectNothingRan prüft, wann ein Ende des Befehls "nichts übertragen"
// heißt: Kopfprüfung (Exit 90 bis 92) und abgelehnte Agent-Weiterleitung -
// aber NIE die Exit-Codes von rsync (23, 24, 255 ...) oder ein Signal.
func TestDirectNothingRan(t *testing.T) {
	for code, want := range map[int]bool{0: false, 1: false, 23: false, 24: false, 89: false, 90: true, 91: true, 92: true, 93: false, 94: false, 255: false} {
		if code == 0 {
			continue
		}
		if got := directNothingRan(dxExit(code)); got != want {
			t.Errorf("Exit %d: %v, erwartet %v", code, got, want)
		}
	}
	for _, e := range []error{ErrAgentForwardingDenied, ErrAgentGrantBusy, ErrRestrictedAgentClosed,
		fmt.Errorf("Anmeldung: %w", ErrAgentForwardingDenied), fmt.Errorf("a: %w", fmt.Errorf("b: %w", ErrRestrictedAgentClosed))} {
		if !directNothingRan(e) {
			t.Errorf("%v: erwartet nichts übertragen", e)
		}
	}
	for _, e := range []error{nil, context.Canceled, context.DeadlineExceeded, errors.New("EOF"), dxSignalError("KILL"), dxSignalError("TERM")} {
		if directNothingRan(e) {
			t.Errorf("%v: fälschlich nichts übertragen", e)
		}
	}
}

// TestDirectExitText prüft die Beschreibung des Befehlsendes fürs Log:
// bereinigt, ohne Serverdaten im Klartext.
func TestDirectExitText(t *testing.T) {
	if got := directExitText(nil); got != "Exit 0" {
		t.Errorf("nil: %q", got)
	}
	if got := directExitText(dxExit(23)); got != "Exit 23" {
		t.Errorf("Exit 23: %q", got)
	}
	if got := directExitText(dxExit(94)); !strings.Contains(got, "ssh -G") || !strings.Contains(got, "94") {
		t.Errorf("Exit 94: %q", got)
	}
	if got := directExitText(dxSignalError("KILL")); got != "Signal KILL" {
		t.Errorf("Signal: %q", got)
	}
	got := directExitText(errors.New("kaputt \x1b[31mrot\x07\nzweite Zeile"))
	if strings.ContainsAny(got, "\x1b\x07\n") {
		t.Errorf("Steuerzeichen im Log: %q", got)
	}
}

// TestDirectStderrSummary prüft die Kürzung von stderr auf die letzte
// aussagekräftige Zeile (Banner-Zeilen mit "@" und Leerzeilen zählen nicht).
func TestDirectStderrSummary(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"\n\n", ""},
		{"Host key verification failed.\n", "Host key verification failed."},
		{"@@@@@@@@\n@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @\n@@@@@@@@\nHost key verification failed.\n", "Host key verification failed."},
		{"@@@@@@@@\n@ WARNING @\n@@@@@@@@\n", ""},
		{"erste\nzweite\n\n", "zweite"},
		{"a\rb\rc", "c"},
		{"  eingerückt  \n", "eingerückt"},
		{"Permission denied (publickey).\r\n", "Permission denied (publickey)."},
	} {
		if got := directStderrSummary(tc.in); got != tc.want {
			t.Errorf("directStderrSummary(%q) = %q, erwartet %q", tc.in, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// TF4.4 Auftragsordner (memFS)
// ---------------------------------------------------------------------------

// dxLieFS lenkt Lstat und Chmod eines memFS um (Angriff: Ordner wird
// zwischen Mkdir und Prüfung ausgetauscht).
type dxLieFS struct {
	*memFS
	lstat    func(p string) (os.FileInfo, error)
	chmodErr error
	// removeDirCalls zählt rmdir-Aufrufe
	removeDirCalls []string
	mkdirErr       error
}

func (l *dxLieFS) Lstat(p string) (os.FileInfo, error) {
	if l.lstat != nil {
		return l.lstat(p)
	}
	return l.memFS.Lstat(p)
}

func (l *dxLieFS) Chmod(p string, mode os.FileMode) error {
	if l.chmodErr != nil {
		return l.chmodErr
	}
	return l.memFS.Chmod(p, mode)
}

func (l *dxLieFS) Mkdir(p string) error {
	if l.mkdirErr != nil {
		return l.mkdirErr
	}
	return l.memFS.Mkdir(p)
}

func (l *dxLieFS) RemoveDir(p string) error {
	l.removeDirCalls = append(l.removeDirCalls, p)
	return l.memFS.RemoveDir(p)
}

// TestDirectCreateJobDir prüft den Auftragsordner: sicherer Name im Home,
// genau 0700, jeder Aufruf ein neuer Ordner.
func TestDirectCreateJobDir(t *testing.T) {
	m := newMemFS("/home/u")
	a, err := createDirectJobDir(m, "/home/u")
	if err != nil {
		t.Fatal(err)
	}
	b, err := createDirectJobDir(m, "/home/u")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("zweimal derselbe Ordner %q", a)
	}
	for _, dir := range []string{a, b} {
		if !validDirectJobDir(dir) || !isDirectJobName(path.Base(dir)) || path.Dir(dir) != "/home/u" {
			t.Errorf("Name/Ort unzulässig: %q", dir)
		}
		n := m.node(dir)
		if n == nil || !n.mode.IsDir() || n.mode.Perm() != 0o700 {
			t.Errorf("%s: %v, erwartet Verzeichnis 0700", dir, n)
		}
	}
	// Im Wurzelverzeichnis als Home
	m2 := newMemFS("/")
	root, err := createDirectJobDir(m2, "/")
	if err != nil || path.Dir(root) != "/" {
		t.Errorf("Home /: %q, %v", root, err)
	}
}

// TestDirectCreateJobDirRejectsUnsafe prüft die Ablehnungen: ungeeignetes
// Home, vorhandener Eintrag an der Stelle (kein Symlink-Trick), Austausch
// zwischen Anlegen und Prüfung, fehlgeschlagenes chmod. Nach jedem Fehler
// bleibt nichts Eigenes liegen - und nie etwas Fremdes gelöscht.
func TestDirectCreateJobDirRejectsUnsafe(t *testing.T) {
	t.Run("Home mit Leerzeichen: nichts angelegt", func(t *testing.T) {
		m := newMemFS("/home/my user")
		l := &dxLieFS{memFS: m}
		if dir, err := createDirectJobDir(l, "/home/my user"); err == nil || dir != "" {
			t.Fatalf("%q, %v", dir, err)
		}
		if n := len(m.nodes); n != 3 { // "/", "/home", "/home/my user"
			t.Errorf("%d Knoten, erwartet 3 (nichts angelegt)", n)
		}
	})
	t.Run("Mkdir scheitert (vorhandener Eintrag): fremdes bleibt, kein rmdir", func(t *testing.T) {
		m := newMemFS("/home/u")
		l := &dxLieFS{memFS: m, mkdirErr: os.ErrExist}
		if _, err := createDirectJobDir(l, "/home/u"); !errors.Is(err, os.ErrExist) {
			t.Fatalf("err = %v", err)
		}
		if len(l.removeDirCalls) != 0 {
			t.Errorf("rmdir nach fehlgeschlagenem Mkdir: %v (würde Fremdes löschen)", l.removeDirCalls)
		}
	})
	t.Run("Mkdir in Home ohne Recht", func(t *testing.T) {
		m := newMemFS("/home/u")
		m.denied["/home/u"] = true
		if _, err := createDirectJobDir(m, "/home/u"); err == nil {
			t.Error("kein Fehler ohne Schreibrecht")
		}
	})
	lies := map[string]func(m *memFS) func(p string) (os.FileInfo, error){
		"Symlink statt Ordner": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) {
				return fakeFileInfo{name: path.Base(p), mode: fs.ModeSymlink | 0o777}, nil
			}
		},
		"Verzeichnis, aber 0755": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) {
				return fakeFileInfo{name: path.Base(p), mode: fs.ModeDir | 0o755}, nil
			}
		},
		"Verzeichnis 0777": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) {
				return fakeFileInfo{name: path.Base(p), mode: fs.ModeDir | 0o777}, nil
			}
		},
		"reguläre Datei": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) {
				return fakeFileInfo{name: path.Base(p), mode: 0o700}, nil
			}
		},
		"Verzeichnis und Symlink zugleich": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) {
				return fakeFileInfo{name: path.Base(p), mode: fs.ModeDir | fs.ModeSymlink | 0o700}, nil
			}
		},
		"Lstat-Fehler": func(m *memFS) func(string) (os.FileInfo, error) {
			return func(p string) (os.FileInfo, error) { return nil, os.ErrPermission }
		},
	}
	for name, lie := range lies {
		t.Run("Lstat lügt: "+name, func(t *testing.T) {
			m := newMemFS("/home/u")
			l := &dxLieFS{memFS: m}
			l.lstat = lie(m)
			if dir, err := createDirectJobDir(l, "/home/u"); err == nil || dir != "" {
				t.Fatalf("%q, %v - erwartet Fehler", dir, err)
			}
			if len(l.removeDirCalls) != 1 {
				t.Errorf("rmdir-Aufrufe %v, erwartet genau einen (eigenen Ordner wieder entfernen)", l.removeDirCalls)
			}
			for p := range m.nodes {
				if strings.Contains(p, directJobPrefix) {
					t.Errorf("Auftragsordner %s blieb liegen", p)
				}
			}
		})
	}
	t.Run("chmod scheitert: Ordner wieder entfernt", func(t *testing.T) {
		m := newMemFS("/home/u")
		l := &dxLieFS{memFS: m, chmodErr: os.ErrPermission}
		if _, err := createDirectJobDir(l, "/home/u"); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("err = %v", err)
		}
		for p := range m.nodes {
			if strings.Contains(p, directJobPrefix) {
				t.Errorf("Auftragsordner %s blieb liegen", p)
			}
		}
	})
}

// TestDirectWriteJobFile prüft die Dateien im Auftragsordner: O_EXCL (ein
// zweites Anlegen scheitert und lässt den Inhalt unberührt), Rechte 0600,
// ein untergeschobener Symlink wird nicht verfolgt, bei Fehlern bleibt nichts liegen.
func TestDirectWriteJobFile(t *testing.T) {
	newJob := func(t *testing.T) (*memFS, string) {
		m := newMemFS("/home/u")
		job, err := createDirectJobDir(m, "/home/u")
		if err != nil {
			t.Fatal(err)
		}
		return m, job
	}
	t.Run("0600 und Inhalt", func(t *testing.T) {
		m, job := newJob(t)
		if err := writeDirectJobFile(m, job, directJobConfig, []byte("inhalt")); err != nil {
			t.Fatal(err)
		}
		n := m.node(job + "/ssh_config")
		if n == nil || n.mode.Perm() != 0o600 || !n.mode.IsRegular() || string(n.data) != "inhalt" {
			t.Errorf("Datei: %+v", n)
		}
	})
	t.Run("zweites Anlegen scheitert, Inhalt bleibt", func(t *testing.T) {
		m, job := newJob(t)
		if err := writeDirectJobFile(m, job, directJobList, []byte("erste")); err != nil {
			t.Fatal(err)
		}
		if err := writeDirectJobFile(m, job, directJobList, []byte("zweite")); !errors.Is(err, os.ErrExist) {
			t.Fatalf("zweites Anlegen: %v, erwartet os.ErrExist", err)
		}
		if got, _ := m.content(job + "/list"); got != "erste" {
			t.Errorf("Inhalt nach dem zweiten Versuch = %q", got)
		}
	})
	t.Run("vorhandener Symlink wird nicht verfolgt", func(t *testing.T) {
		m, job := newJob(t)
		m.addFile("/home/u/opfer", "geheim", 0o600, time.Now())
		m.addLink(job+"/known_hosts", "/home/u/opfer")
		if err := writeDirectJobFile(m, job, directJobKnownHosts, []byte("boese")); err == nil {
			t.Fatal("Schreiben durch einen Symlink gelang")
		}
		if got, _ := m.content("/home/u/opfer"); got != "geheim" {
			t.Errorf("Ziel des Symlinks verändert: %q", got)
		}
		if n := m.node(job + "/known_hosts"); n == nil || n.mode&fs.ModeSymlink == 0 {
			t.Error("der fremde Symlink wurde ersetzt oder gelöscht")
		}
	})
	t.Run("chmod scheitert: Datei entfernt", func(t *testing.T) {
		m, job := newJob(t)
		l := &dxLieFS{memFS: m, chmodErr: os.ErrPermission}
		if err := writeDirectJobFile(l, job, directJobConfig, []byte("x")); err == nil {
			t.Fatal("kein Fehler")
		}
		if m.node(job+"/ssh_config") != nil {
			t.Error("Datei blieb nach dem Fehler liegen")
		}
	})
	t.Run("Schreiben scheitert: Datei entfernt", func(t *testing.T) {
		m, job := newJob(t)
		m.failContent = "ZZZ"
		m.failAfter = 1
		if err := writeDirectJobFile(m, job, directJobList, []byte("ZZZ langer Inhalt")); err == nil {
			t.Fatal("kein Fehler")
		}
		if m.node(job+"/list") != nil {
			t.Error("halb geschriebene Datei blieb liegen")
		}
	})
	t.Run("Ordner fehlt", func(t *testing.T) {
		m := newMemFS("/home/u")
		if err := writeDirectJobFile(m, "/home/u/.ssh-easy-xfer-0123456789abcdef", directJobList, nil); err == nil {
			t.Error("kein Fehler ohne Ordner")
		}
	})
	t.Run("leere Datei ist erlaubt", func(t *testing.T) {
		m, job := newJob(t)
		if err := writeDirectJobFile(m, job, directJobList, nil); err != nil {
			t.Fatal(err)
		}
		if n := m.node(job + "/list"); n == nil || len(n.data) != 0 {
			t.Errorf("Datei: %+v", n)
		}
	})
}

// TestDirectRemoveJobDir prüft das Löschen: nur die vier festen Namen (als
// reguläre Datei, nie einem Symlink folgend), dann rmdir. Fremdes lässt den
// Ordner stehen; ein Pfad, der nicht wie ein Auftragsordner heißt, wird nie angefasst.
func TestDirectRemoveJobDir(t *testing.T) {
	newJob := func(t *testing.T) (*memFS, string) {
		m := newMemFS("/home/u")
		job, err := createDirectJobDir(m, "/home/u")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{directJobList, directJobKnownHosts, directJobConfig, directJobPublicKey} {
			if err := writeDirectJobFile(m, job, name, []byte(name)); err != nil {
				t.Fatal(err)
			}
		}
		return m, job
	}
	t.Run("alles weg", func(t *testing.T) {
		m, job := newJob(t)
		if err := removeDirectJobDir(m, job); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(dxPaths(m), ","), directJobPrefix) {
			t.Errorf("Reste: %v", dxPaths(m))
		}
	})
	t.Run("teilweise angelegt", func(t *testing.T) {
		m := newMemFS("/home/u")
		job, _ := createDirectJobDir(m, "/home/u")
		_ = writeDirectJobFile(m, job, directJobConfig, []byte("x"))
		if err := removeDirectJobDir(m, job); err != nil || m.node(job) != nil {
			t.Errorf("err=%v, Ordner da=%v", err, m.node(job) != nil)
		}
	})
	t.Run("fremde Datei: Ordner bleibt", func(t *testing.T) {
		m, job := newJob(t)
		m.addFile(job+"/fremd.txt", "wichtig", 0o600, time.Now())
		if err := removeDirectJobDir(m, job); err == nil {
			t.Error("rmdir hätte scheitern müssen")
		}
		if got, ok := m.content(job + "/fremd.txt"); !ok || got != "wichtig" {
			t.Error("fremde Datei gelöscht")
		}
		if m.node(job) == nil {
			t.Error("Ordner mit fremdem Inhalt wurde entfernt")
		}
	})
	t.Run("Symlink mit festem Namen: nicht folgen, nicht löschen", func(t *testing.T) {
		m := newMemFS("/home/u")
		job, _ := createDirectJobDir(m, "/home/u")
		m.addFile("/home/u/opfer", "geheim", 0o600, time.Now())
		m.addLink(job+"/list", "/home/u/opfer")
		if err := removeDirectJobDir(m, job); err == nil {
			t.Error("rmdir hätte wegen des Symlinks scheitern müssen")
		}
		if got, _ := m.content("/home/u/opfer"); got != "geheim" {
			t.Error("Ziel des Symlinks gelöscht")
		}
		if n := m.node(job + "/list"); n == nil || n.mode&fs.ModeSymlink == 0 {
			t.Error("Symlink wurde entfernt oder ersetzt")
		}
	})
	t.Run("Verzeichnis mit festem Namen: nicht angefasst", func(t *testing.T) {
		m := newMemFS("/home/u")
		job, _ := createDirectJobDir(m, "/home/u")
		m.addFile(job+"/list/inhalt", "x", 0o600, time.Now())
		if err := removeDirectJobDir(m, job); err == nil {
			t.Error("rmdir hätte scheitern müssen")
		}
		if _, ok := m.content(job + "/list/inhalt"); !ok {
			t.Error("Inhalt eines Verzeichnisses namens list gelöscht")
		}
	})
	for _, bad := range []string{
		"/home/u/Documents", "/home/u", "/", "/home/u/.ssh-easy-xfer-", "/home/u/.ssh-easy-xfer-0123456789ABCDEF",
		"/home/u/.ssh-easy-xfer-0123456789abcde", "/home/u/.ssh-easy-xfer-0123456789abcdefg", "/home/u/x/.ssh-easy-xfer-0123456789abcdef/..",
		"/home/u/.ssh-easy-xfer-0123456789abcdef/", "relativ/.ssh-easy-xfer-0123456789abcdef", "/home/my user/.ssh-easy-xfer-0123456789abcdef",
		"", "/home/u/.ssh-easy-xfer-0123456789abcdex",
	} {
		t.Run("kein Auftragsordner: "+bad, func(t *testing.T) {
			m := newMemFS("/home/u")
			m.addFile("/home/u/Documents/list", "wichtig", 0o600, time.Now())
			m.addFile("/home/u/Documents/ssh_config", "wichtig", 0o600, time.Now())
			before := len(m.nodes)
			if err := removeDirectJobDir(m, bad); err == nil {
				t.Errorf("kein Fehler für %q", bad)
			}
			if len(m.nodes) != before {
				t.Errorf("Knoten verändert: vorher %d, nachher %d", before, len(m.nodes))
			}
		})
	}
	t.Run("Auftragsordner ist ein Symlink auf einen Ordner: Ziel unberührt", func(t *testing.T) {
		m := newMemFS("/home/u")
		m.addFile("/home/u/opfer/list", "wichtig", 0o600, time.Now())
		job := "/home/u/.ssh-easy-xfer-0123456789abcdef"
		m.addLink(job, "/home/u/opfer")
		if err := removeDirectJobDir(m, job); err == nil {
			t.Error("rmdir auf einem Symlink darf scheitern")
		}
		if got, _ := m.content("/home/u/opfer/list"); got != "wichtig" {
			t.Error("Datei im Ziel des Symlinks gelöscht")
		}
	})
	t.Run("Auftragsordner ist eine Datei", func(t *testing.T) {
		m := newMemFS("/home/u")
		job := "/home/u/.ssh-easy-xfer-0123456789abcdef"
		m.addFile(job, "kein Ordner", 0o600, time.Now())
		if err := removeDirectJobDir(m, job); err == nil {
			t.Error("kein Fehler")
		}
		if got, _ := m.content(job); got != "kein Ordner" {
			t.Error("Datei gelöscht")
		}
	})
}

// dxPaths liefert alle Pfade eines memFS (sortiert).
func dxPaths(m *memFS) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for p := range m.nodes {
		out = append(out, p)
	}
	sortStrings(out)
	return out
}

// sortStrings sortiert (ohne zusätzliche Importe in den Tests).
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// TestDirectIsJobName prüft die Namenserkennung: genau Präfix + 16
// Kleinbuchstaben-Hex.
func TestDirectIsJobName(t *testing.T) {
	for name, want := range map[string]bool{
		".ssh-easy-xfer-0123456789abcdef": true, ".ssh-easy-xfer-ffffffffffffffff": true, ".ssh-easy-xfer-0000000000000000": true,
		".ssh-easy-xfer-0123456789ABCDEF": false, ".ssh-easy-xfer-0123456789abcde": false, ".ssh-easy-xfer-0123456789abcdef0": false,
		".ssh-easy-xfer-": false, "": false, "ssh-easy-xfer-0123456789abcdef": false, ".ssh-easy-xfer-0123456789abcdeg": false,
		".ssh-easy-xfer-0123456789abcd\u00e9": false, " .ssh-easy-xfer-0123456789abcdef": false, ".ssh-easy-xfer-0123456789abcdef ": false,
		".ssh-easy-copy-0123456789abcdef": false,
	} {
		if got := isDirectJobName(name); got != want {
			t.Errorf("isDirectJobName(%q) = %v", name, got)
		}
	}
}

// dxStaleHome baut ein Home mit alten und neuen Auftragsordnern.
func dxStaleHome(t *testing.T, now time.Time) (*memFS, map[string]string) {
	t.Helper()
	m := newMemFS("/home/u")
	made := map[string]string{}
	mk := func(label, name string, age time.Duration, withFiles bool) {
		dir := "/home/u/" + name
		m.nodes[dir] = &memNode{mode: fs.ModeDir | 0o700, modTime: now.Add(-age)}
		if withFiles {
			m.nodes[dir+"/list"] = &memNode{mode: 0o600, data: []byte("x")}
			m.nodes[dir+"/ssh_config"] = &memNode{mode: 0o600, data: []byte("x")}
		}
		made[label] = dir
	}
	mk("alt", ".ssh-easy-xfer-0123456789abcdef", 48*time.Hour, true)
	mk("neu", ".ssh-easy-xfer-fedcba9876543210", time.Hour, true)
	mk("fast24", ".ssh-easy-xfer-1111111111111111", directStaleAge-time.Second, true)
	mk("genau24", ".ssh-easy-xfer-2222222222222222", directStaleAge, true)
	mk("Grossbuchstaben", ".ssh-easy-xfer-0123456789ABCDEF", 72*time.Hour, true)
	mk("zu kurz", ".ssh-easy-xfer-0123456789abcde", 72*time.Hour, true)
	mk("anderer Name", ".ssh-easy-other-0123456789abcdef", 72*time.Hour, true)
	mk("Dokumente", "Documents", 72*time.Hour, true)
	m.nodes["/home/u/.ssh-easy-xfer-3333333333333333"] = &memNode{mode: 0o600, data: []byte("Datei"), modTime: now.Add(-72 * time.Hour)}
	made["Datei"] = "/home/u/.ssh-easy-xfer-3333333333333333"
	m.nodes["/home/u/opfer"] = &memNode{mode: fs.ModeDir | 0o755, modTime: now.Add(-72 * time.Hour)}
	m.nodes["/home/u/opfer/list"] = &memNode{mode: 0o600, data: []byte("wichtig")}
	m.nodes["/home/u/.ssh-easy-xfer-4444444444444444"] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/home/u/opfer", modTime: now.Add(-72 * time.Hour)}
	made["Symlink"] = "/home/u/.ssh-easy-xfer-4444444444444444"
	mk("fremder Inhalt", ".ssh-easy-xfer-5555555555555555", 72*time.Hour, true)
	m.nodes["/home/u/.ssh-easy-xfer-5555555555555555/fremd.txt"] = &memNode{mode: 0o600, data: []byte("wichtig")}
	return m, made
}

// TestDirectCleanupStaleJobs prüft das Aufräumen liegen gebliebener
// Auftragsordner: nur passende Namen, nur echte Verzeichnisse, nur ab 24 h
// (ab genau 24 h ja, eine Sekunde weniger nein), Fremdes bleibt.
func TestDirectCleanupStaleJobs(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	m, made := dxStaleHome(t, now)
	log := &dxLog{}
	cleanupStaleDirectJobs(m, "/home/u", now, log.add)
	gone := func(label string) bool { return m.node(made[label]) == nil }
	for _, label := range []string{"alt", "genau24"} {
		if !gone(label) {
			t.Errorf("%s: sollte entfernt sein", label)
		}
	}
	for _, label := range []string{"neu", "fast24", "Grossbuchstaben", "zu kurz", "anderer Name", "Dokumente", "Datei", "Symlink", "fremder Inhalt"} {
		if gone(label) {
			t.Errorf("%s: darf nicht entfernt werden", label)
		}
	}
	if got, _ := m.content("/home/u/opfer/list"); got != "wichtig" {
		t.Error("Ziel des Symlinks angefasst")
	}
	if got, _ := m.content("/home/u/.ssh-easy-xfer-5555555555555555/fremd.txt"); got != "wichtig" {
		t.Error("fremde Datei im alten Ordner gelöscht")
	}
	// Der alte Ordner mit Fremdem bleibt stehen und wird im Log gemeldet
	if len(log.containing("nicht entfernt")) != 1 {
		t.Errorf("Log: %q, erwartet genau eine Meldung zum Ordner mit Fremdem", log.text())
	}
	// Dokumente behalten ihre Dateien
	if _, ok := m.content("/home/u/Documents/list"); !ok {
		t.Error("Documents/list gelöscht")
	}
}

// TestDirectCleanupStaleJobsLimit prüft: je Lauf höchstens directMaxStaleJobs
// (20) Ordner; der Rest folgt beim nächsten Lauf.
func TestDirectCleanupStaleJobsLimit(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	m := newMemFS("/home/u")
	for i := 0; i < 25; i++ {
		dir := fmt.Sprintf("/home/u/.ssh-easy-xfer-%016x", i)
		m.nodes[dir] = &memNode{mode: fs.ModeDir | 0o700, modTime: now.Add(-48 * time.Hour)}
	}
	if directMaxStaleJobs != 20 {
		t.Fatalf("directMaxStaleJobs = %d, der Test geht von 20 aus", directMaxStaleJobs)
	}
	count := func() int {
		n := 0
		for p := range m.nodes {
			if strings.Contains(p, directJobPrefix) {
				n++
			}
		}
		return n
	}
	cleanupStaleDirectJobs(m, "/home/u", now, nil)
	if got := count(); got != 5 {
		t.Errorf("nach dem ersten Lauf %d Ordner übrig, erwartet 5", got)
	}
	cleanupStaleDirectJobs(m, "/home/u", now, nil)
	if got := count(); got != 0 {
		t.Errorf("nach dem zweiten Lauf %d Ordner übrig, erwartet 0", got)
	}
}

// TestDirectCleanupStaleJobsFreshCheck prüft die frische Prüfung vor dem
// Löschen: Wurde der Ordner inzwischen ersetzt (jetzt neu oder ein Symlink),
// bleibt er stehen.
func TestDirectCleanupStaleJobsFreshCheck(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for name, lie := range map[string]func(p string) (os.FileInfo, error){
		"inzwischen neu": func(p string) (os.FileInfo, error) {
			return fakeFileInfo{name: path.Base(p), mode: fs.ModeDir | 0o700, modTime: now}, nil
		},
		"inzwischen Symlink": func(p string) (os.FileInfo, error) {
			return fakeFileInfo{name: path.Base(p), mode: fs.ModeSymlink | 0o777, modTime: now.Add(-72 * time.Hour)}, nil
		},
		"inzwischen kein Verzeichnis": func(p string) (os.FileInfo, error) {
			return fakeFileInfo{name: path.Base(p), mode: 0o600, modTime: now.Add(-72 * time.Hour)}, nil
		},
		"Lstat-Fehler": func(p string) (os.FileInfo, error) { return nil, os.ErrPermission },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMemFS("/home/u")
			dir := "/home/u/.ssh-easy-xfer-0123456789abcdef"
			m.nodes[dir] = &memNode{mode: fs.ModeDir | 0o700, modTime: now.Add(-72 * time.Hour)}
			l := &dxLieFS{memFS: m}
			var seen bool
			l.lstat = func(p string) (os.FileInfo, error) {
				if p == dir {
					seen = true
					return lie(p)
				}
				return m.Lstat(p)
			}
			cleanupStaleDirectJobs(l, "/home/u", now, nil)
			if !seen {
				t.Fatal("die frische Prüfung per Lstat fehlt")
			}
			if m.node(dir) == nil {
				t.Error("Ordner trotz geänderter Lage gelöscht")
			}
		})
	}
	// ReadDir-Fehler: kein Absturz
	m := newMemFS("/home/u")
	m.denied["/home/u"] = true
	cleanupStaleDirectJobs(m, "/home/u", now, nil)
	cleanupStaleDirectJobs(m, "/nicht/vorhanden", now, nil)
}

// ---------------------------------------------------------------------------
// TF4.5 rsync-Ausgabe
// ---------------------------------------------------------------------------

// dxRsyncEvents sammelt, was rsyncOutput meldet.
type dxRsyncEvents struct {
	progress []string
	names    []string
}

// out liefert einen rsyncOutput, der in e sammelt.
func (e *dxRsyncEvents) out() *rsyncOutput {
	return &rsyncOutput{
		onProgress: func(n int64, files int) { e.progress = append(e.progress, fmt.Sprintf("%d/%d", n, files)) },
		onName:     func(name string) { e.names = append(e.names, name) },
	}
}

// TestDirectRsyncOutputBasics prüft die Zerlegung: "\r" und "\n" trennen
// Zeilen, Fortschritt und Namen werden unterschieden, leere Zeilen und
// Meldungen von rsync selbst sind keine Namen.
func TestDirectRsyncOutputBasics(t *testing.T) {
	var ev dxRsyncEvents
	o := ev.out()
	in := "sending incremental file list\n" +
		"projekt/\n" +
		"projekt/main.go\n" +
		"         12,345  45%    1.23MB/s    0:00:01 (xfr#1, to-chk=5/9)\r" +
		"      1,234,567 100%    2.00MB/s    0:00:02 (xfr#2, to-chk=0/9)\r\n" +
		"\n" +
		"rsync: [sender] link_stat \"/x\" failed: No such file or directory (2)\n" +
		"rsync error: some files/attrs were not transferred (code 23) at main.c(1338) [sender=3.2.7]\n" +
		"rsync warning: some files vanished before they could be transferred (code 24)\n" +
		"\r\r\n   \n"
	if n, err := o.Write([]byte(in)); n != len(in) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if !reflect.DeepEqual(ev.progress, []string{"12345/1", "1234567/2"}) {
		t.Errorf("Fortschritt = %v", ev.progress)
	}
	// "sending incremental file list" ist für rsync ein Name-Zeile; wichtig: keine rsync-Meldungen
	for _, n := range ev.names {
		if strings.HasPrefix(n, "rsync:") || strings.HasPrefix(n, "rsync error:") || strings.HasPrefix(n, "rsync warning:") || strings.TrimSpace(n) == "" {
			t.Errorf("Meldung/leere Zeile als Name gemeldet: %q", n)
		}
	}
	if !reflect.DeepEqual(ev.names[len(ev.names)-2:], []string{"projekt", "projekt/main.go"}) {
		t.Errorf("Namen = %q (Verzeichnis ohne Schrägstrich am Ende)", ev.names)
	}
}

// TestDirectRsyncOutputSplitAnywhere prüft: Wo die Write-Grenzen liegen, ist
// egal - Byte für Byte und zufällig zerteilt ergibt dieselben Meldungen wie
// auf einmal (auch ein "\r\n" oder ein Name über mehrere Writes).
func TestDirectRsyncOutputSplitAnywhere(t *testing.T) {
	stream := []byte("projekt/\nprojekt/\xc3\xa4.txt\n" +
		"      1.234.567  45%    1.23MB/s    0:00:01 (xfr#3, to-chk=7/10)\r" +
		"      2,345,678  60%    1.23MB/s    0:00:01 (xfr#4, to-chk=6/10)\r\n" +
		"  9'999'999B 100% 1.00MB/s 0:00:02 (xfr#5, to-chk=0/10)\r" +
		"letzte Zeile ohne Ende")
	var whole dxRsyncEvents
	_, _ = whole.out().Write(stream)
	if len(whole.progress) != 3 || len(whole.names) != 2 {
		t.Fatalf("Gesamtlauf: %v / %q", whole.progress, whole.names)
	}
	var bytewise dxRsyncEvents
	o := bytewise.out()
	for _, b := range stream {
		_, _ = o.Write([]byte{b})
	}
	if !reflect.DeepEqual(bytewise, whole) {
		t.Errorf("Byte für Byte: %+v, erwartet %+v", bytewise, whole)
	}
	rng := rand.New(rand.NewSource(94))
	for round := 0; round < 200; round++ {
		var ev dxRsyncEvents
		o := ev.out()
		rest := stream
		for len(rest) > 0 {
			n := 1 + rng.Intn(len(rest))
			if rng.Intn(3) == 0 {
				n = 1 + rng.Intn(5)
			}
			n = min(n, len(rest))
			_, _ = o.Write(rest[:n])
			rest = rest[n:]
		}
		if !reflect.DeepEqual(ev, whole) {
			t.Fatalf("Runde %d: %+v, erwartet %+v", round, ev, whole)
		}
	}
	// Die unfertige letzte Zeile wird nie gemeldet
	for _, n := range whole.names {
		if strings.Contains(n, "letzte Zeile") {
			t.Errorf("unfertige Zeile gemeldet: %q", n)
		}
	}
}

// TestDirectParseRsyncProgress prüft die Fortschrittszeile: Trenner, Suffix,
// riesige und fehlende Zahlen, Fehlformate.
func TestDirectParseRsyncProgress(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		bytes int64
		files int
		ok    bool
	}{
		{"Komma", "   1,234,567  45%  1.00MB/s  0:00:01 (xfr#3, to-chk=1/2)", 1234567, 3, true},
		{"Punkt", "1.234.567 45% 1.00MB/s 0:00:01 (xfr#3, to-chk=1/2)", 1234567, 3, true},
		{"Hochkomma", "1'234'567 45% 1.00MB/s 0:00:01 (xfr#3, to-chk=1/2)", 1234567, 3, true},
		{"ohne Trenner", "1234567 45% 1.00MB/s 0:00:01 (xfr#3, to-chk=1/2)", 1234567, 3, true},
		{"mit B", "1,234,567B 45% 1.00MB/s 0:00:01 (xfr#3, to-chk=1/2)", 1234567, 3, true},
		{"nur Null", "0 0% 0.00kB/s 0:00:00", 0, -1, true},
		{"xfr# fehlt", "1,000 5% 1.00MB/s 0:00:01", 1000, -1, true},
		{"xfr# ohne Zahl", "1,000 5% 1.00MB/s 0:00:01 (xfr#, to-chk=1/2)", 1000, -1, true},
		{"xfr# riesig", "1,000 5% 1.00MB/s 0:00:01 (xfr#99999999999999999999999, to-chk=0/1)", 1000, math.MaxInt32, true},
		{"xfr# 2^31", "1,000 5% 1.00MB/s 0:00:01 (xfr#2147483648, to-chk=0/1)", 1000, math.MaxInt32, true},
		{"Bytes riesig", "99999999999999999999999999 100% 1.00MB/s 0:00:01 (xfr#1, to-chk=0/1)", math.MaxInt64, 1, true},
		{"Bytes 19 Ziffern", "9999999999999999999 100% 1.00MB/s 0:00:01", math.MaxInt64, -1, true},
		{"Bytes 18 Ziffern", "999999999999999999 100% 1.00MB/s 0:00:01", 999999999999999999, -1, true},
		{"führende Nullen", "000000000000000000000012 5% 1.00MB/s 0:00:01", 12, -1, true},
		{"Prozent Kommazahl ist keine Zeile", "1,000 5.5% 1.00MB/s 0:00:01", 0, -1, false},
		{"Prozent ohne Zeichen", "1,000 5 1.00MB/s", 0, -1, false},
		{"Prozent leer", "1,000 % 1.00MB/s", 0, -1, false},
		{"Buchstaben in Bytes", "1.5M 5% 1.00MB/s 0:00:01", 0, -1, false},
		{"negativ", "-5 5% 1.00MB/s", 0, -1, false},
		{"nur Trenner", ",,, 5% 1.00MB/s", 0, -1, false},
		{"eine Spalte", "12345", 0, -1, false},
		{"leer", "", 0, -1, false},
		{"Name mit Prozent", "rabatt 50% off", 0, -1, false},
		{"Dateiname wie Zahl", "123 45%x", 0, -1, false},
	}
	for _, tc := range cases {
		b, f, ok := parseRsyncProgress(tc.line)
		if ok != tc.ok || (ok && (b != tc.bytes || f != tc.files)) {
			t.Errorf("%s: (%d, %d, %v), erwartet (%d, %d, %v)", tc.name, b, f, ok, tc.bytes, tc.files, tc.ok)
		}
	}
}

// TestDirectParseHelpers prüft parseRsyncXfr, parseCappedInt und allDigits.
func TestDirectParseHelpers(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"(xfr#12, to-chk=0/1)", 12}, {"xfr#0", 0}, {"xfr#007", 7}, {"kein", -1}, {"xfr#", -1}, {"xfr#x", -1}, {"", -1},
		{"xfr#2147483647", math.MaxInt32}, {"xfr#2147483648", math.MaxInt32}, {"xfr#" + strings.Repeat("9", 40), math.MaxInt32},
		{"xfr#5 xfr#9", 5},
	} {
		if got := parseRsyncXfr(tc.in); got != tc.want {
			t.Errorf("parseRsyncXfr(%q) = %d, erwartet %d", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"", 0}, {"0", 0}, {"000", 0}, {"12", 12}, {"0012", 12}, {"999999999999999999", 999999999999999999},
		{"9999999999999999999", math.MaxInt64}, {strings.Repeat("9", 100), math.MaxInt64}, {"9223372036854775807", math.MaxInt64},
		{"9223372036854775808", math.MaxInt64},
	} {
		if got := parseCappedInt(tc.in); got != tc.want {
			t.Errorf("parseCappedInt(%q) = %d, erwartet %d", tc.in, got, tc.want)
		}
	}
	for s, want := range map[string]bool{"": true, "123": true, "12a": false, "a": false, " 1": false, "1,2": false, dxRunes(0x0661): false} {
		if got := allDigits(s); got != want {
			t.Errorf("allDigits(%q) = %v", s, got)
		}
	}
}

// TestDirectRsyncNameLine prüft die Namenszeilen: Kürzung an UTF-8-Grenzen,
// Verzeichnis-Schrägstrich, Meldungen von rsync, Steuerzeichen bleiben
// (bereinigt wird erst bei der Anzeige).
func TestDirectRsyncNameLine(t *testing.T) {
	for _, line := range []string{"", " ", "\t", "rsync: x", "rsync error: y (code 23)", "rsync warning: z", "/"} {
		if name, ok := rsyncNameLine(line); ok {
			t.Errorf("%q fälschlich als Name %q", line, name)
		}
	}
	for line, want := range map[string]string{
		"datei.txt": "datei.txt", "ordner/": "ordner", "a/b/c.txt": "a/b/c.txt", "rsyncfile": "rsyncfile",
		"rsync-Notizen.txt": "rsync-Notizen.txt", "\x1b[31mrot": "\x1b[31mrot", "Übung ä.txt": "Übung ä.txt",
	} {
		if name, ok := rsyncNameLine(line); !ok || name != want {
			t.Errorf("rsyncNameLine(%q) = %q, %v", line, name, ok)
		}
	}
	// Kürzung
	long := strings.Repeat("a", 5000)
	name, ok := rsyncNameLine(long)
	if !ok || len(name) != rsyncMaxName+len("…") || !strings.HasSuffix(name, "…") {
		t.Errorf("lange ASCII-Zeile: %d Bytes, %v", len(name), ok)
	}
	exact := strings.Repeat("a", rsyncMaxName)
	if name, _ := rsyncNameLine(exact); name != exact {
		t.Errorf("genau %d Bytes dürfen nicht gekürzt werden (%d)", rsyncMaxName, len(name))
	}
	if name, _ := rsyncNameLine(exact + "b"); !strings.HasSuffix(name, "…") {
		t.Errorf("%d Bytes müssen gekürzt werden", rsyncMaxName+1)
	}
	// Mehrbyte-Zeichen: nie mitten im Zeichen schneiden
	for _, tc := range []struct{ name, unit string }{
		{"ä (2 Bytes)", "ä"}, {"Euro (3 Bytes)", dxRunes(0x20ac)}, {"CJK (3 Bytes)", dxRunes(0x6f22)}, {"Emoji (4 Bytes)", dxRunes(0x1f600)},
	} {
		for pad := 0; pad < 5; pad++ {
			line := strings.Repeat("x", pad) + strings.Repeat(tc.unit, 2000)
			name, ok := rsyncNameLine(line)
			if !ok || !utf8.ValidString(name) || len(name) > rsyncMaxName+len("…") || !strings.HasSuffix(name, "…") {
				t.Errorf("%s, pad %d: gültig=%v, %d Bytes", tc.name, pad, utf8.ValidString(name), len(name))
			}
		}
	}
	// Ungültiges UTF-8 geht durch, ohne Absturz
	if name, ok := rsyncNameLine("\xff\xfe\xfd"); !ok || name == "" {
		t.Errorf("ungültiges UTF-8: %q, %v", name, ok)
	}
	if name, ok := rsyncNameLine(strings.Repeat("\xff", 3000)); !ok || len(name) > rsyncMaxName+len("…") {
		t.Errorf("langes ungültiges UTF-8: %d Bytes, %v", len(name), ok)
	}
}

// TestDirectRsyncOutputLongLines prüft: Zeilen über 4096 Bytes werden
// verworfen (auch wenn sie wie Fortschritt beginnen), die nächste normale
// Zeile gilt wieder; genau 4096 Bytes sind noch erlaubt.
func TestDirectRsyncOutputLongLines(t *testing.T) {
	var ev dxRsyncEvents
	o := ev.out()
	long := "1,000 50% 1.00MB/s 0:00:01 (xfr#7, to-chk=0/1)" + strings.Repeat(" ", rsyncMaxLine)
	_, _ = o.Write([]byte(long + "\nnormal.txt\n"))
	if len(ev.progress) != 0 {
		t.Errorf("überlange Fortschrittszeile gewertet: %v", ev.progress)
	}
	if !reflect.DeepEqual(ev.names, []string{"normal.txt"}) {
		t.Errorf("Namen = %q", ev.names)
	}
	// Über mehrere Writes (die Zeile wächst über die Grenze)
	ev = dxRsyncEvents{}
	o = ev.out()
	for i := 0; i < 10; i++ {
		_, _ = o.Write([]byte(strings.Repeat("z", 1000)))
	}
	_, _ = o.Write([]byte("\rkurz\r"))
	if !reflect.DeepEqual(ev.names, []string{"kurz"}) {
		t.Errorf("nach der überlangen Zeile: %q", ev.names)
	}
	// Grenze genau
	ev = dxRsyncEvents{}
	o = ev.out()
	_, _ = o.Write([]byte(strings.Repeat("a", rsyncMaxLine) + "\n" + strings.Repeat("b", rsyncMaxLine+1) + "\nc\n"))
	if len(ev.names) != 2 || len(ev.names[0]) != rsyncMaxName+len("…") || ev.names[1] != "c" {
		var lens []int
		for _, n := range ev.names {
			lens = append(lens, len(n))
		}
		t.Errorf("Grenze: Namenlängen %v, erwartet [%d 1]", lens, rsyncMaxName+len("…"))
	}
	// Endlose Ausgabe ohne Zeilenende: Speicher bleibt klein
	ev = dxRsyncEvents{}
	o = ev.out()
	chunk := bytes.Repeat([]byte("q"), 1<<16)
	for i := 0; i < 256; i++ { // 16 MiB
		_, _ = o.Write(chunk)
	}
	if cap(o.line) > 4*rsyncMaxLine {
		t.Errorf("Zeilenpuffer wuchs auf %d Bytes", cap(o.line))
	}
}

// TestDirectRsyncOutputNilCallbacks prüft: Fehlende Rückrufe (nach dem Ende
// der Übertragung gesperrt) lassen nichts abstürzen.
func TestDirectRsyncOutputNilCallbacks(t *testing.T) {
	o := &rsyncOutput{}
	if n, err := o.Write([]byte("name\n1,000 5% 1.00MB/s 0:00:01 (xfr#1, to-chk=0/1)\r")); n == 0 || err != nil {
		t.Errorf("Write = %d, %v", n, err)
	}
	var w interface{ Write([]byte) (int, error) } = o
	_, _ = w.Write(nil)
}

// TestDirectValidRemoteTarget prüft validDirectRemoteTarget (Sicherheitsfix
// 2026-12-08): Ein Zielpfad mit *, ?, [ oder \\ in IRGENDEINER Komponente geht
// nie direkt (rsync auf Server 2 löst ihn bei -s als Muster auf), Leerzeichen,
// Klammern { } und Punkte sind erlaubt; leere, relative und nicht bereinigte
// Pfade bleiben abgelehnt (validBulkBase).
func TestDirectValidRemoteTarget(t *testing.T) {
	cases := []struct {
		dir string
		ok  bool
	}{
		{"/srv/b", true}, {"/", true}, {"/srv/mit leer zeichen", true}, {"/srv/{a,b}", true}, {"/srv/a.b", true},
		{"/srv/Season (1)", true}, {"/srv/a:b", true}, {"/srv/-x", true}, {"/srv/" + strings.Repeat("a", 200), true},
		{"/srv/b*", false}, {"/srv/b?", false}, {"/srv/[b]", false}, {"/srv/b[", false}, {"/srv/b]", true},
		{"/srv/b\\x", false}, {"/srv/a*/b", false}, {"/*", false}, {"/srv/?/b", false},
		{"", false}, {"rel", false}, {"./x", false}, {"/srv/../x", false}, {"/srv//x", false}, {"/srv/x/", false},
		{"/srv/a\nb", false}, {"/srv/a\x00b", false},
		// Beispiele aus dem Sicherheitsfix (rsync deutet Muster im Ziel aus)
		{"/srv/b/Season [1]", false}, {"/srv/b/x*", false}, {"/srv/b/q?", false}, {"/srv/b/a\\b", false},
		{"/srv/x*/b", false}, {"/srv/b/{a,b}", true}, {"/srv/b/a b", true},
	}
	for _, tc := range cases {
		if got := validDirectRemoteTarget(tc.dir); got != tc.ok {
			t.Errorf("validDirectRemoteTarget(%q) = %v, erwartet %v", tc.dir, got, tc.ok)
		}
	}
	for _, c := range directPatternChars {
		if validDirectRemoteTarget("/srv/a" + string(c) + "b") {
			t.Errorf("Musterzeichen %q in directPatternChars wird nicht abgelehnt", c)
		}
	}
	if !strings.ContainsAny(directPatternChars, "*?[\\") || len(directPatternChars) < 4 {
		t.Errorf("directPatternChars = %q, erwartet mindestens * ? [ und Backslash", directPatternChars)
	}
}
