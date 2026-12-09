// Paket main - Tests: Schwelle für den Direktweg Server 1 -> Server 2 (Build 95)
//
// Der Risikohinweis „direkt oder über diesen PC“ erscheint nur noch, wenn
// der Auftrag mindestens directPromptMinFiles (10.000) Dateien ODER
// directPromptMinBytes (1 GiB) umfasst. Darunter läuft der Auftrag still über
// lokal: keine Vorprüfung, kein Hinweis, kein Agent, eine Logzeile.
//
// Geprüft werden
//   - die Entscheidung (directWorthOffering) und die Zählung (directJobSize)
//     samt Grenzen und Überlauf,
//   - der ganze Ablauf in der Oberfläche unter und über der Schwelle (Fake-
//     Server dxServer, Standardwerte der Schwelle),
//   - awaitDirect am Gate mit Fake-FileInfo (Plan, Grund, Abbruch, Abbruch
//     des Kontexts, Erfassungsgrenze),
//   - Abbruch am Gate (Esc, Schließen des Datei-Managers, q im Hinweis),
//   - gleiches Konto: bleibt unabhängig von der Größe bei der Vorprüfung,
//   - die Zählung nur der Einträge, die wirklich direkt gingen (Review-Fund
//     Build 95): vorhandene oberste Ziele (directCandidates), Fold-
//     Kollisionen, Pipes und Geräte (directCandidateSize), die gemeinsame
//     Zählung copyTally, die Schnittmenge directIntersect, der Abbruch
//     während der Zielabfrage und die Logzeile ohne neues Ziel.
//
// Die Schwelle ist eine Paketvariable: offerDefaults stellt die Standardwerte
// her und setzt sie nach dem Test zurück. Die bestehenden Abläufe in
// filemanager_direct_ui_test.go senken sie in newDXUI auf 1 Datei / 1 Byte.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// offerInfo ist ein Fake-FileInfo mit frei wählbarem Typ und Größe (wie sie
// ein Server meldet, auch absurd oder negativ).
type offerInfo struct {
	mode fs.FileMode
	size int64
}

func (i offerInfo) Name() string       { return "x" }
func (i offerInfo) Size() int64        { return i.size }
func (i offerInfo) Mode() fs.FileMode  { return i.mode }
func (i offerInfo) ModTime() time.Time { return time.Time{} }
func (i offerInfo) IsDir() bool        { return i.mode.IsDir() }
func (i offerInfo) Sys() any           { return nil }

// offerDefaults setzt die Schwelle auf die Standardwerte (10.000 Dateien,
// 1 GiB) und stellt den vorherigen Stand nach dem Test wieder her.
func offerDefaults(t *testing.T) {
	t.Helper()
	oldF, oldB := directPromptMinFiles, directPromptMinBytes
	directPromptMinFiles, directPromptMinBytes = 10000, 1<<30
	t.Cleanup(func() { directPromptMinFiles, directPromptMinBytes = oldF, oldB })
}

// offerNodes liefert n erfasste reguläre Dateien der Größe size.
func offerNodes(n int, size int64) []copyNode {
	nodes := make([]copyNode, n)
	for i := range nodes {
		nodes[i] = copyNode{rel: "f", top: "f", info: offerInfo{mode: 0o644, size: size}}
	}
	return nodes
}

// offerHarness ist der Aufbau für awaitDirect: ein Kopiervorgang mit Gate,
// Ereigniskanal und Log, ohne dass runCopy läuft.
type offerHarness struct {
	run    *copyRun
	events chan copyEvent
	gate   chan directAnswer
	log    *dxLog
	// cancel - bricht den Eltern-Kontext des Vorgangs ab (wie Esc)
	cancel context.CancelFunc
}

// newOfferHarness baut den Aufbau. buf: Puffer des Ereigniskanals (0 =
// ungepuffert, niemand liest).
func newOfferHarness(t *testing.T, buf int) *offerHarness {
	t.Helper()
	h := &offerHarness{events: make(chan copyEvent, buf), gate: make(chan directAnswer, 1), log: &dxLog{}}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	req := copyRequest{
		src: newCopySource(), dst: newMemFS("/srv/b"), srcDir: "/home/a", dstDir: "/srv/b",
		directGate: h.gate, logf: h.log.add,
	}
	run, stop := newCopyRun(ctx, req, h.events, nil)
	h.run = run
	t.Cleanup(func() { stop(); cancel() })
	return h
}

// await ruft awaitDirect in einer eigenen Goroutine auf (sie blockiert am
// Gate) und liefert den Kanal mit dem Rückgabewert.
func (h *offerHarness) await(nodes []copyNode) <-chan []copyNode {
	done := make(chan []copyNode, 1)
	go func() { done <- h.run.awaitDirect(nodes) }()
	return done
}

// offer wartet auf das Angebot am Ereigniskanal.
func (h *offerHarness) offer(t *testing.T) directOffer {
	t.Helper()
	select {
	case ev := <-h.events:
		if ev.directOffer == nil {
			t.Fatalf("Meldung %+v, erwartet directOffer", ev)
		}
		return *ev.directOffer
	case <-time.After(5 * time.Second):
		t.Fatal("kein Angebot innerhalb von 5 s")
	}
	return directOffer{}
}

// noOffer prüft, dass kein Angebot und keine andere Meldung im Kanal liegt.
func (h *offerHarness) noOffer(t *testing.T) {
	t.Helper()
	select {
	case ev := <-h.events:
		t.Errorf("unerwartete Meldung %+v, erwartet kein Angebot", ev)
	default:
	}
}

// result wartet auf den Rückgabewert von awaitDirect.
func (h *offerHarness) result(t *testing.T, done <-chan []copyNode) []copyNode {
	t.Helper()
	select {
	case nodes := <-done:
		return nodes
	case <-time.After(5 * time.Second):
		t.Fatal("awaitDirect kehrte innerhalb von 5 s nicht zurück")
	}
	return nil
}

// offerRunCopy führt runCopy mit einem neuen Gate aus. Jedes Angebot
// beantwortet respond am Gate (nil = nie antworten); Angebote werden
// gesammelt. Liefert Ergebnis, Angebote und das Gate (zum Prüfen, ob es
// unberührt blieb).
func offerRunCopy(t *testing.T, ctx context.Context, req copyRequest, respond func(o directOffer) directAnswer) (copyResult, []directOffer, chan directAnswer) {
	t.Helper()
	gate := make(chan directAnswer, 1)
	req.directGate = gate
	events := make(chan copyEvent, 256)
	answers := make(chan copyConflictAnswer, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCopy(ctx, req, events, answers)
	}()
	var offers []directOffer
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev := <-events:
			switch {
			case ev.directOffer != nil:
				offers = append(offers, *ev.directOffer)
				if respond != nil {
					gate <- respond(*ev.directOffer)
				}
			case ev.conflict != "":
				t.Errorf("unerwartete Rückfrage für %s", ev.conflict)
				answers <- copyAnswerAbort
			case ev.result != nil:
				<-done
				return *ev.result, offers, gate
			}
		case <-timeout:
			t.Fatal("runCopy hängt (20 s)")
		}
	}
}

// offerStart wählt name, drückt key (f5/f6) und Enter und liefert das erste
// Kommando des Kopiervorgangs, ohne eine Meldung abzuarbeiten (confirm in
// filemanager_direct_ui_test.go arbeitet sie ab).
func offerStart(t *testing.T, u *dxUI, name, key string) tea.Cmd {
	t.Helper()
	m := cursorTo(t, u.m, name)
	m = pressRun(t, m, key)
	if m.fm.dialog != fmDialogCopyConfirm {
		t.Fatalf("Dialog %v, erwartet Bestätigung", m.fm.dialog)
	}
	updated, cmd := m.Update(keyMsgFor("enter"))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v; erwartet sofort Fortschritt (Server 1 -> Server 2 erfasst zuerst)", u.m.fm.dialog, cmd != nil)
	}
	return cmd
}

// offerTrace sammelt, was beim Abarbeiten der Meldungen passiert ist.
type offerTrace struct {
	// dialogs - alle Dialoge, die nach einer Meldung offen waren
	dialogs map[fmDialog]bool
	offers  []directOffer
	results []copyResult
	// screens - Bildschirmtexte nach jeder Meldung
	screens []string
	// cmd - Folgekommando beim Anhalten
	cmd tea.Cmd
}

// offerDrive arbeitet die Meldungen des Kopiervorgangs ab, bis ein Dialog
// der Vorprüfung (Wartedialog, Hinweis), eine Rückfrage oder das Ende
// erreicht ist.
func offerDrive(t *testing.T, u *dxUI, cmd tea.Cmd) offerTrace {
	t.Helper()
	tr := offerTrace{dialogs: map[fmDialog]bool{}}
	for i := 0; i < 5000 && cmd != nil; i++ {
		ev, ok := cfExec(t, cmd).(fmCopyEventMsg)
		if !ok {
			t.Fatalf("unerwartete Nachricht, erwartet fmCopyEventMsg")
		}
		if ev.event.directOffer != nil {
			tr.offers = append(tr.offers, *ev.event.directOffer)
		}
		if ev.event.result != nil {
			tr.results = append(tr.results, *ev.event.result)
		}
		updated, follow := u.m.Update(ev)
		u.m = updated.(AppModel)
		cmd = follow
		tr.dialogs[u.m.fm.dialog] = true
		tr.screens = append(tr.screens, u.screen())
		switch u.m.fm.dialog {
		case fmDialogNone, fmDialogDirectCheck, fmDialogDirectRisk, fmDialogOverwrite:
			tr.cmd = cmd
			return tr
		}
	}
	tr.cmd = cmd
	return tr
}

// serverCalls zählt alle Befehle, die irgendein Fake-Server der Sitzung
// bekommen hat.
func (u *dxUI) serverCalls() int {
	n := 0
	for _, srv := range []*dxServer{u.panel, u.own, u.dst} {
		n += len(srv.callList())
	}
	return n
}

// offerFallbackPrefix liefert den festen Anfang der Zeile „Direktweg nicht
// möglich: …“ in der Sprache des Modells (vor dem %s).
func offerFallbackPrefix(u *dxUI) string {
	return strings.TrimSpace(strings.SplitN(u.m.tr(txtFMDirectFallback), "%s", 2)[0])
}

// ---------------------------------------------------------------------------
// Entscheidung und Zählung
// ---------------------------------------------------------------------------

// TestDirectOfferDefaultValues prüft die Standardwerte der Schwelle: genau
// 10.000 Dateien und genau 1 GiB (Nutzerwunsch 2026-12-09). Ein stilles
// Verschieben der Werte soll auffallen, nicht erst in der Praxis.
func TestDirectOfferDefaultValues(t *testing.T) {
	if directPromptMinFiles != 10000 {
		t.Errorf("directPromptMinFiles = %d, erwartet 10000", directPromptMinFiles)
	}
	if directPromptMinBytes != 1<<30 {
		t.Errorf("directPromptMinBytes = %d, erwartet 1073741824 (1 GiB)", directPromptMinBytes)
	}
}

// TestDirectWorthOffering prüft die Entscheidung an den Grenzen: Der Hinweis
// kommt ab EINER der beiden Grenzen (ODER, nicht UND) und jeweils
// einschließlich (>=, nicht >): knapp darunter nie, genau darauf immer.
func TestDirectWorthOffering(t *testing.T) {
	offerDefaults(t)
	const gib = int64(1) << 30
	for _, tc := range []struct {
		files int
		bytes int64
		want  bool
	}{
		{9999, gib - 1, false},
		{10000, 0, true},
		{0, gib, true},
		{9999, gib, true},
		{10000, gib - 1, true},
		{0, 0, false},
		{1, 1, false},
		{1, 1 << 40, true},
		{1 << 30, 0, true},
		{10001, gib + 1, true},
	} {
		if got := directWorthOffering(tc.files, tc.bytes); got != tc.want {
			t.Errorf("directWorthOffering(%d, %d) = %v, erwartet %v", tc.files, tc.bytes, got, tc.want)
		}
	}
}

// TestDirectWorthOfferingFollowsVariables prüft, dass die Entscheidung die
// Paketvariablen liest (nicht fest verdrahtete Zahlen): Mit 3 Dateien /
// 15 Bytes genau auf der Grenze wird angeboten, eine Datei bzw. ein Byte
// weniger nicht.
func TestDirectWorthOfferingFollowsVariables(t *testing.T) {
	offerDefaults(t)
	directPromptMinFiles, directPromptMinBytes = 3, 15
	for _, tc := range []struct {
		files int
		bytes int64
		want  bool
	}{{3, 0, true}, {2, 14, false}, {2, 15, true}, {0, 14, false}} {
		if got := directWorthOffering(tc.files, tc.bytes); got != tc.want {
			t.Errorf("Grenzen 3/15: directWorthOffering(%d, %d) = %v, erwartet %v", tc.files, tc.bytes, got, tc.want)
		}
	}
}

// TestDirectJobSize prüft die Zählung wie beim Kopieren: Verzeichnisse
// zählen nicht, Symlinks als Datei mit 0 Bytes (Bytes nur für reguläre
// Dateien), negative Größen eines bösartigen Servers als 0, eine Summe über
// MaxInt64 sättigt statt zu überlaufen, fehlende Infos werden übersprungen.
func TestDirectJobSize(t *testing.T) {
	dir := offerInfo{mode: fs.ModeDir | 0o755, size: 4096}
	file := func(size int64) offerInfo { return offerInfo{mode: 0o644, size: size} }
	link := offerInfo{mode: fs.ModeSymlink | 0o777, size: 99}
	for _, tc := range []struct {
		name  string
		nodes []copyNode
		files int
		bytes int64
	}{
		{"leer", nil, 0, 0},
		{"nur Verzeichnisse", []copyNode{{info: dir}, {info: dir}}, 0, 0},
		{"Verzeichnis zählt nicht", []copyNode{{info: dir}, {info: file(10)}}, 1, 10},
		{"Symlink: Datei ohne Bytes", []copyNode{{info: link}}, 1, 0},
		{"Symlink neben Datei", []copyNode{{info: link}, {info: file(7)}}, 2, 7},
		{"negative Größe zählt 0", []copyNode{{info: file(-5)}, {info: file(3)}}, 2, 3},
		{"negative Größe nach positiver zieht nichts ab", []copyNode{{info: file(10)}, {info: file(-5)}, {info: file(-100)}}, 3, 10},
		{"nur negative Größe", []copyNode{{info: file(math.MinInt64)}}, 1, 0},
		{"zweimal MaxInt64", []copyNode{{info: file(math.MaxInt64)}, {info: file(math.MaxInt64)}}, 2, math.MaxInt64},
		{"MaxInt64 plus 1", []copyNode{{info: file(math.MaxInt64)}, {info: file(1)}}, 2, math.MaxInt64},
		{"info nil wird übersprungen", []copyNode{{info: nil}, {info: file(4)}}, 1, 4},
		{"nur info nil", []copyNode{{info: nil}}, 0, 0},
		{"Gerätedatei zählt als Datei ohne Bytes", []copyNode{{info: offerInfo{mode: fs.ModeDevice | 0o600, size: 77}}}, 1, 0},
		{"Verzeichnis mit riesiger Größe", []copyNode{{info: offerInfo{mode: fs.ModeDir, size: math.MaxInt64}}}, 0, 0},
	} {
		files, bytes := directJobSize(tc.nodes)
		if files != tc.files || bytes != tc.bytes {
			t.Errorf("%s: directJobSize = %d Dateien / %d Bytes, erwartet %d / %d", tc.name, files, bytes, tc.files, tc.bytes)
		}
	}
}

// ---------------------------------------------------------------------------
// Ablauf in der Oberfläche
// ---------------------------------------------------------------------------

// TestDirectBelowThresholdIsSilent prüft den Ablauf mit den Standardwerten
// und einer kleinen Datei (Server 1 -> Server 2): Es erscheint nie der Warte-
// oder Risikodialog, kein Server bekommt einen Befehl (keine Vorprüfung, kein
// rsync, kein Agent), die Datei liegt über lokal am Ziel, das Log hat genau
// eine Zeile „Direktweg nicht angeboten“ und nie „Direktweg möglich“, die
// Meldung nennt keinen Grund, das Ergebnis trägt directBelowThreshold, und
// die Weg-Anzeige nennt „über lokal“.
func TestDirectBelowThresholdIsSilent(t *testing.T) {
	u := newDXUI(t, true)
	offerDefaults(t)
	tr := offerDrive(t, u, offerStart(t, u, "notiz.txt", "f5"))
	if tr.dialogs[fmDialogDirectCheck] || tr.dialogs[fmDialogDirectRisk] {
		t.Errorf("Dialoge %v; erwartet nie Warte- oder Risikodialog unter der Schwelle", tr.dialogs)
	}
	if u.m.fm.dialog != fmDialogNone || len(tr.results) != 1 {
		t.Fatalf("Dialog %v, Ergebnisse %d; erwartet Ende ohne Dialog", u.m.fm.dialog, len(tr.results))
	}
	if len(tr.offers) != 0 {
		t.Errorf("Angebote %v, erwartet keines", tr.offers)
	}
	if n := u.serverCalls(); n != 0 || u.agentCalls() != 0 {
		t.Errorf("Serverbefehle %d (mit Agent %d), erwartet keine Vorprüfung, kein rsync, kein Agent", n, u.agentCalls())
	}
	if got, ok := u.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("notiz.txt am Ziel = %q (da: %v), erwartet hallo über lokal", got, ok)
	}
	log := u.logText()
	if n := strings.Count(log, "Direktweg nicht angeboten"); n != 1 {
		t.Errorf("Logzeilen „Direktweg nicht angeboten“ = %d, erwartet genau 1:\n%s", n, log)
	}
	if strings.Contains(log, directReasonLog(directOK)) {
		t.Errorf("Log enthält „%s“, erwartet nie unter der Schwelle:\n%s", directReasonLog(directOK), log)
	}
	if res := tr.results[0]; res.directReason != directBelowThreshold || res.directFiles != 0 || res.files != 1 {
		t.Errorf("Ergebnis directReason=%v directFiles=%d files=%d, erwartet directBelowThreshold/0/1", res.directReason, res.directFiles, res.files)
	}
	if msg := u.m.fm.message; strings.Contains(msg, "Direktweg") || strings.Contains(msg, offerFallbackPrefix(u)) {
		t.Errorf("Meldung %q, erwartet ohne Grundanzeige", msg)
	}
	route, sawRoute := u.m.tr(txtFMCopyRouteLocal), false
	for _, screen := range tr.screens {
		if strings.Contains(screen, route) {
			sawRoute = true
		}
		if strings.Contains(screen, offerFallbackPrefix(u)) {
			t.Errorf("Fortschritt mit Grundanzeige:\n%s", screen)
		}
	}
	if !sawRoute {
		t.Errorf("keine Weg-Anzeige %q im Fortschritt", route)
	}
}

// TestDirectBelowThresholdMoveIsSilent prüft dasselbe für F6 (Verschieben,
// anderes Konto): Die Quelle verliert nur nach erfolgreicher Kopie, ohne
// Dialog der Vorprüfung, ohne Serverbefehl.
func TestDirectBelowThresholdMoveIsSilent(t *testing.T) {
	u := newDXUI(t, true)
	offerDefaults(t)
	tr := offerDrive(t, u, offerStart(t, u, "notiz.txt", "f6"))
	if tr.dialogs[fmDialogDirectCheck] || tr.dialogs[fmDialogDirectRisk] || u.m.fm.dialog != fmDialogNone {
		t.Fatalf("Dialoge %v, Ende %v; erwartet still", tr.dialogs, u.m.fm.dialog)
	}
	if n := u.serverCalls(); n != 0 {
		t.Errorf("Serverbefehle %d, erwartet 0", n)
	}
	if got, ok := u.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("notiz.txt am Ziel = %q (da: %v)", got, ok)
	}
	if dxHas(u.srcMem, "/home/a/notiz.txt") {
		t.Errorf("Quelle noch da nach erfolgreichem Verschieben")
	}
	if n := strings.Count(u.logText(), "Direktweg nicht angeboten"); n != 1 {
		t.Errorf("Logzeilen = %d, erwartet 1", n)
	}
}

// TestDirectThresholdEdges prüft die Grenzen am Ordner mit 3 Dateien à
// 5 Bytes und einem leeren Unterordner (Verzeichnisse zählen nicht): 3
// Dateien bzw. 15 Bytes als Grenze -> Hinweis (einschließlich), nach „j“
// genau ein rsync; 4 Dateien bzw. 16 Bytes -> still über lokal, der
// Unterordner hebt die Zahl nicht auf 4. Das Angebot meldet die richtigen
// Zahlen (3 Dateien, 15 Bytes).
func TestDirectThresholdEdges(t *testing.T) {
	const noLimitFiles, noLimitBytes = 1_000_000, int64(1) << 40
	for _, tc := range []struct {
		name  string
		minF  int
		minB  int64
		offer bool
	}{
		{"3 Dateien = Grenze", 3, noLimitBytes, true},
		{"4 Dateien über der Zahl", 4, noLimitBytes, false},
		{"15 Bytes = Grenze", noLimitFiles, 15, true},
		{"16 Bytes über der Zahl", noLimitFiles, 16, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDXUI(t, true)
			directPromptMinFiles, directPromptMinBytes = tc.minF, tc.minB
			u.srcMem.addDir("/home/a/viele", 0o755)
			for _, n := range []string{"a", "b", "c"} {
				u.srcMem.addFile("/home/a/viele/"+n, "hallo", 0o644, time.Now())
			}
			u.srcMem.addDir("/home/a/viele/sub", 0o755)
			u.m = runCmd(t, u.m, u.m.fmReloadPanel(0, "viele", 0, nil))
			tr := offerDrive(t, u, offerStart(t, u, "viele", "f5"))
			if tc.offer {
				if u.m.fm.dialog != fmDialogDirectCheck || tr.cmd == nil || len(tr.offers) != 1 {
					t.Fatalf("Dialog %v, Angebote %v; erwartet Wartedialog der Vorprüfung nach einem Angebot", u.m.fm.dialog, tr.offers)
				}
				if tr.offers[0] != (directOffer{files: 3, bytes: 15}) {
					t.Errorf("Angebot = %+v, erwartet 3 Dateien / 15 Bytes (Unterordner zählt nicht)", tr.offers[0])
				}
				updated, _ := u.m.Update(cfExec(t, tr.cmd))
				u.m = updated.(AppModel)
				if u.m.fm.dialog != fmDialogDirectRisk {
					t.Fatalf("Dialog %v, erwartet Risikohinweis", u.m.fm.dialog)
				}
				u.finish(t, u.key("j"))
				if n := len(u.own.rsyncCalls()); n != 1 {
					t.Errorf("rsync-Aufrufe = %d, erwartet 1", n)
				}
				if n := strings.Count(u.logText(), "Direktweg nicht angeboten"); n != 0 {
					t.Errorf("Logzeile „nicht angeboten“ trotz Angebot (%d)", n)
				}
			} else {
				if tr.dialogs[fmDialogDirectCheck] || tr.dialogs[fmDialogDirectRisk] || u.m.fm.dialog != fmDialogNone {
					t.Fatalf("Dialoge %v, Ende %v; erwartet still unter der Grenze", tr.dialogs, u.m.fm.dialog)
				}
				if n := u.serverCalls(); n != 0 {
					t.Errorf("Serverbefehle %d, erwartet 0", n)
				}
				if n := strings.Count(u.logText(), "Direktweg nicht angeboten"); n != 1 {
					t.Errorf("Logzeilen „nicht angeboten“ = %d, erwartet 1", n)
				}
			}
			for _, n := range []string{"a", "b", "c"} {
				if got, ok := u.dstMem.content("/srv/b/viele/" + n); !ok || got != "hallo" {
					t.Errorf("viele/%s am Ziel = %q (da: %v), erwartet hallo", n, got, ok)
				}
			}
			if !dxHas(u.dstMem, "/srv/b/viele/sub") {
				t.Errorf("leerer Unterordner fehlt am Ziel")
			}
			u.clean()
		})
	}
}

// TestDirectSameAccountIgnoresThreshold prüft: Bei gleichem Konto (kein
// Schlüssel verlässt den PC) bleibt alles wie in Build 94, auch mit einer
// einzelnen kleinen Datei und den Standardwerten: Es gibt kein Gate, sofort
// den Wartedialog der Vorprüfung, rsync mit dem Server-Befehl ohne Agent,
// keinen Hinweis und keine Logzeile „nicht angeboten“.
func TestDirectSameAccountIgnoresThreshold(t *testing.T) {
	u := newDXUI(t, false)
	offerDefaults(t)
	cmd := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogDirectCheck || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v; erwartet Wartedialog der Vorprüfung", u.m.fm.dialog, cmd != nil)
	}
	if u.m.fm.copy.directGate != nil {
		t.Errorf("Gate gesetzt bei gleichem Konto, erwartet keines (unabhängig von der Größe)")
	}
	updated, follow := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || follow == nil {
		t.Fatalf("Dialog %v; erwartet sofort Kopieren ohne Hinweis", u.m.fm.dialog)
	}
	u.finish(t, follow)
	calls := u.panel.rsyncCalls()
	if len(calls) != 1 || calls[0].command != directRsyncServerCommand || calls[0].agent != nil {
		t.Errorf("rsync-Aufrufe = %+v, erwartet einer mit dem Server-Befehl ohne Agent", calls)
	}
	if u.agentCalls() != 0 {
		t.Errorf("Befehle mit Agent = %d, erwartet 0", u.agentCalls())
	}
	if got, ok := u.srcMem.content("/home/a/ziel/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("ziel/notiz.txt = %q (da: %v), erwartet hallo", got, ok)
	}
	if strings.Contains(u.logText(), "Direktweg nicht angeboten") {
		t.Errorf("Logzeile „nicht angeboten“ bei gleichem Konto:\n%s", u.logText())
	}
	u.clean()
}

// ---------------------------------------------------------------------------
// awaitDirect am Gate
// ---------------------------------------------------------------------------

// TestDirectAwaitOffersAtThreshold prüft awaitDirect mit Fake-FileInfo und
// den Standardwerten: 10.000 Knoten bzw. ein Knoten mit 1 GiB melden ein
// Angebot mit den richtigen Zahlen (und warten dann am Gate); 9.999 Knoten
// mit zusammen 1 GiB - 1 melden keines, setzen directBelowThreshold und
// schreiben genau eine Logzeile.
func TestDirectAwaitOffersAtThreshold(t *testing.T) {
	const gib = int64(1) << 30
	t.Run("10000 Dateien", func(t *testing.T) {
		offerDefaults(t)
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(10000, 0))
		if got := h.offer(t); got != (directOffer{files: 10000, bytes: 0}) {
			t.Errorf("Angebot = %+v, erwartet 10000 Dateien / 0 Bytes", got)
		}
		h.gate <- directAnswer{}
		if nodes := h.result(t, done); len(nodes) != 10000 {
			t.Errorf("Rückgabe %d Knoten, erwartet 10000 (über lokal weiter)", len(nodes))
		}
		if lines := h.log.containing("nicht angeboten"); len(lines) != 0 {
			t.Errorf("Logzeile trotz Angebot: %v", lines)
		}
	})
	t.Run("ein Knoten mit 1 GiB", func(t *testing.T) {
		offerDefaults(t)
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(1, gib))
		if got := h.offer(t); got != (directOffer{files: 1, bytes: gib}) {
			t.Errorf("Angebot = %+v, erwartet 1 Datei / 1 GiB", got)
		}
		h.gate <- directAnswer{}
		h.result(t, done)
	})
	t.Run("9999 Dateien mit 1 GiB minus 1", func(t *testing.T) {
		offerDefaults(t)
		h := newOfferHarness(t, 4)
		nodes := offerNodes(9999, (gib-1)/9999)
		nodes[0].info = offerInfo{mode: 0o644, size: (gib-1)/9999 + (gib-1)%9999}
		if _, sum := directJobSize(nodes); sum != gib-1 {
			t.Fatalf("Testaufbau: Summe %d, erwartet %d", sum, gib-1)
		}
		if got := h.result(t, h.await(nodes)); len(got) != 9999 {
			t.Errorf("Rückgabe %d Knoten, erwartet 9999", len(got))
		}
		h.noOffer(t)
		if h.run.result.directReason != directBelowThreshold {
			t.Errorf("directReason = %v, erwartet directBelowThreshold", h.run.result.directReason)
		}
		if lines := h.log.containing("Direktweg nicht angeboten"); len(lines) != 1 {
			t.Errorf("Logzeilen = %v, erwartet genau eine", lines)
		}
		if len(h.gate) != 0 {
			t.Errorf("Gate belegt, erwartet unberührt")
		}
	})
}

// TestDirectAwaitAnswers prüft die Antworten am Gate: Ein Plan landet in
// req.direct (nur dort liest ihn runDirect); ein Grund (Vorprüfung
// gescheitert, „n“) landet in result.directReason und req.direct bleibt
// leer; directOK ohne Plan ändert nichts; ein Abbruch liefert nil und setzt
// cancelled; ein Plan in einer Abbruch-Antwort wird aufgeräumt.
func TestDirectAwaitAnswers(t *testing.T) {
	offerDefaults(t)
	directPromptMinFiles = 1
	t.Run("Plan", func(t *testing.T) {
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(2, 1))
		h.offer(t)
		plan := &directPlan{}
		h.gate <- directAnswer{plan: plan}
		if nodes := h.result(t, done); len(nodes) != 2 {
			t.Errorf("Rückgabe %d Knoten, erwartet 2", len(nodes))
		}
		if h.run.req.direct != plan || h.run.result.cancelled || h.run.result.directReason != directOK {
			t.Errorf("req.direct=%p (erwartet %p), cancelled=%v, Grund=%v", h.run.req.direct, plan, h.run.result.cancelled, h.run.result.directReason)
		}
	})
	t.Run("Grund", func(t *testing.T) {
		for _, reason := range []directReason{directKillUnsafe, directUserChoice, directTimeout, directConnectFailed} {
			h := newOfferHarness(t, 4)
			done := h.await(offerNodes(2, 1))
			h.offer(t)
			h.gate <- directAnswer{reason: reason}
			if nodes := h.result(t, done); len(nodes) != 2 {
				t.Errorf("Grund %v: Rückgabe %d Knoten, erwartet 2", reason, len(nodes))
			}
			if h.run.result.directReason != reason || h.run.req.direct != nil || h.run.result.cancelled {
				t.Errorf("Grund %v: directReason=%v, direct=%v, cancelled=%v", reason, h.run.result.directReason, h.run.req.direct, h.run.result.cancelled)
			}
		}
	})
	t.Run("directOK ohne Plan", func(t *testing.T) {
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(2, 1))
		h.offer(t)
		h.gate <- directAnswer{}
		h.result(t, done)
		if h.run.result.directReason != directOK || h.run.req.direct != nil {
			t.Errorf("directReason=%v, direct=%v; erwartet unverändert", h.run.result.directReason, h.run.req.direct)
		}
	})
	t.Run("Abbruch", func(t *testing.T) {
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(2, 1))
		h.offer(t)
		h.gate <- directAnswer{abort: true, plan: plan}
		if nodes := h.result(t, done); nodes != nil {
			t.Errorf("Rückgabe %d Knoten, erwartet nil (abgebrochen)", len(nodes))
		}
		if !h.run.result.cancelled || h.run.req.direct != nil {
			t.Errorf("cancelled=%v, direct=%v; erwartet abgebrochen ohne Plan", h.run.result.cancelled, h.run.req.direct)
		}
		dxJobGone(t, f.srcMem, plan)
	})
}

// TestDirectAwaitContextCancel prüft den Abbruch des Kontexts (Esc im
// Fortschritt, Datei-Manager geschlossen): wartend am Gate -> nil und
// cancelled; blockiert schon das Senden des Angebots (niemand liest) ->
// ebenso, ohne zu hängen; ein im selben Augenblick gesendeter Plan wird
// aufgeräumt, gleich ob awaitDirect ihn noch liest oder schon der Abbruch
// gewinnt (Gate und Abbruch sind gleichzeitig bereit; 40 Durchläufe decken
// beide Zweige der Auswahl ab).
func TestDirectAwaitContextCancel(t *testing.T) {
	offerDefaults(t)
	directPromptMinFiles = 1
	t.Run("wartend am Gate", func(t *testing.T) {
		h := newOfferHarness(t, 4)
		done := h.await(offerNodes(2, 1))
		h.offer(t)
		h.cancel()
		if nodes := h.result(t, done); nodes != nil || !h.run.result.cancelled {
			t.Errorf("Rückgabe %v, cancelled=%v; erwartet nil und abgebrochen", nodes != nil, h.run.result.cancelled)
		}
	})
	t.Run("Angebot blockiert", func(t *testing.T) {
		h := newOfferHarness(t, 0)
		done := h.await(offerNodes(2, 1))
		time.Sleep(20 * time.Millisecond)
		select {
		case nodes := <-done:
			t.Fatalf("awaitDirect kehrte ohne Leser und ohne Abbruch zurück (%d Knoten)", len(nodes))
		default:
		}
		h.cancel()
		if nodes := h.result(t, done); nodes != nil || !h.run.result.cancelled {
			t.Errorf("Rückgabe %v, cancelled=%v; erwartet nil und abgebrochen", nodes != nil, h.run.result.cancelled)
		}
	})
	t.Run("Plan gleichzeitig mit dem Abbruch", func(t *testing.T) {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		for i := 0; i < 40; i++ {
			f := newDXFixture()
			plan := f.plan(t, directModeRemote)
			// Ungepufferter Kanal: awaitDirect hängt am Senden des Angebots.
			// Der Plan liegt schon im Gate; nimmt der Test das Angebot ab,
			// bricht er sofort ab - awaitDirect sieht dann Gate UND Abbruch
			// gleichzeitig bereit, die Auswahl entscheidet zufällig
			h := newOfferHarness(t, 0)
			done := h.await(offerNodes(2, 1))
			// Mit einem Prozessor und kurzer Pause hängt awaitDirect sicher am
			// Senden; Annehmen und Abbrechen laufen dann ohne Unterbrechung
			time.Sleep(time.Millisecond)
			h.gate <- directAnswer{plan: plan}
			h.offer(t)
			h.cancel()
			if nodes := h.result(t, done); nodes != nil && h.run.req.direct == nil {
				t.Fatalf("Durchlauf %d: Knoten ohne Plan zurückgegeben", i)
			}
			if h.run.req.direct != nil {
				// awaitDirect las den Plan vor dem Abbruch: dann gehört er
				// runDirect (räumt ihn auf); hier selbst aufräumen
				h.run.req.direct.discard()
			} else if !h.run.result.cancelled {
				t.Fatalf("Durchlauf %d: weder Plan übernommen noch abgebrochen", i)
			}
			dxJobGone(t, f.srcMem, plan)
		}
	})
	t.Run("schon abgebrochen beim Eintritt", func(t *testing.T) {
		h := newOfferHarness(t, 4)
		h.cancel()
		got := h.result(t, h.await(offerNodes(3, 1)))
		h.noOffer(t)
		if len(got) != 3 || h.run.result.directReason != directOK {
			t.Errorf("Rückgabe %d Knoten, Grund %v; erwartet 3 und keinen Grund (nichts zu entscheiden)", len(got), h.run.result.directReason)
		}
	})
}

// TestDirectAwaitNothingToDecide prüft die Fälle ohne Entscheidung: Erfassungs-
// grenze erreicht (nodes == nil) oder nichts erfasst (leer) -> kein Angebot,
// kein Grund, keine Logzeile; ohne Gate (gleiches Konto, Lokaler PC) ändert
// auch ein riesiger Auftrag nichts - keine Meldung, keine Logzeile.
func TestDirectAwaitNothingToDecide(t *testing.T) {
	offerDefaults(t)
	for name, nodes := range map[string][]copyNode{"nil": nil, "leer": {}} {
		h := newOfferHarness(t, 4)
		got := h.result(t, h.await(nodes))
		h.noOffer(t)
		if len(got) != 0 || h.run.result.directReason != directOK || len(h.log.all()) != 0 || h.run.result.cancelled {
			t.Errorf("%s: Rückgabe %d, Grund %v, Log %v, cancelled=%v; erwartet nichts", name, len(got), h.run.result.directReason, h.log.all(), h.run.result.cancelled)
		}
	}
	h := newOfferHarness(t, 4)
	h.run.req.directGate = nil
	done := h.await(offerNodes(20000, 1<<20))
	if got := h.result(t, done); len(got) != 20000 {
		t.Errorf("ohne Gate: Rückgabe %d Knoten, erwartet 20000", len(got))
	}
	h.noOffer(t)
	if h.run.result.directReason != directOK || len(h.log.all()) != 0 {
		t.Errorf("ohne Gate: Grund %v, Log %v; erwartet unberührt", h.run.result.directReason, h.log.all())
	}
}

// TestDirectRunCopyGateScanLimit prüft die Erfassungsgrenze im ganzen
// Kopiervorgang: Wird sie erreicht (bösartiger oder riesiger Baum), kopiert
// runCopy nichts und bietet auch nichts an, selbst wenn die Schwelle auf 1
// steht - es gibt nichts, wofür man sich entscheiden könnte.
func TestDirectRunCopyGateScanLimit(t *testing.T) {
	defer limitKeep()()
	offerDefaults(t)
	directPromptMinFiles = 1
	copyMaxEntries = 3
	f := newDXFixture()
	res, offers, gate := offerRunCopy(t, context.Background(), f.request(nil, "projekt"), nil)
	if len(offers) != 0 || len(gate) != 0 {
		t.Errorf("Angebote %v, Gate belegt %d; erwartet nichts", offers, len(gate))
	}
	if len(res.failures) != 1 || !errors.Is(res.failures[0].err, errCopyLimit) || res.files != 0 {
		t.Errorf("Fehler %v, Dateien %d; erwartet genau den Fehler der Erfassungsgrenze", res.failures, res.files)
	}
	if dxHas(f.dstMem, "/srv/b/projekt") {
		t.Errorf("trotz Grenze kopiert")
	}
}

// TestDirectRunCopyGateAnswers prüft die Antworten im ganzen Kopiervorgang
// (runCopy mit Gate, über der Schwelle): Plan -> der Direktweg läuft (ein
// rsync mit Agent, Dateien direkt übertragen); Grund -> über lokal, der Grund
// steht im Ergebnis; Abbruch -> nichts kopiert, Ergebnis abgebrochen, Plan
// aufgeräumt; kleine Aufträge unter der Schwelle -> kein Angebot, Ergebnis
// directBelowThreshold.
func TestDirectRunCopyGateAnswers(t *testing.T) {
	offerDefaults(t)
	directPromptMinFiles = 5
	t.Run("Plan", func(t *testing.T) {
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		req := f.request(nil, "projekt", "notiz.txt")
		res, offers, _ := offerRunCopy(t, context.Background(), req, func(directOffer) directAnswer { return directAnswer{plan: plan} })
		if len(offers) != 1 || offers[0].files != 5 || offers[0].bytes != 27 {
			t.Errorf("Angebote %+v, erwartet eines mit 5 Dateien / 27 Bytes", offers)
		}
		if res.cancelled || len(res.failures) != 0 || res.directFiles != 5 || res.directReason != directOK {
			t.Errorf("Ergebnis %+v; erwartet fünf Dateien direkt, kein Fehler", res)
		}
		if calls := f.src.rsyncCalls(); len(calls) != 1 || calls[0].command != directRsyncRemoteCommand || calls[0].agent == nil {
			t.Errorf("rsync-Aufrufe %+v, erwartet einer mit Remote-Befehl und Agent", calls)
		}
		dxJobGone(t, f.srcMem, plan)
	})
	t.Run("Grund", func(t *testing.T) {
		f := newDXFixture()
		req := f.request(nil, "projekt", "notiz.txt")
		res, _, _ := offerRunCopy(t, context.Background(), req, func(directOffer) directAnswer { return directAnswer{reason: directKillUnsafe} })
		if res.cancelled || res.directFiles != 0 || res.files != 5 || res.directReason != directKillUnsafe {
			t.Errorf("Ergebnis %+v; erwartet 5 Dateien über lokal mit Grund directKillUnsafe", res)
		}
		if n := len(f.src.rsyncCalls()); n != 0 {
			t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
		}
		if got, ok := f.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
			t.Errorf("notiz.txt = %q (da: %v)", got, ok)
		}
	})
	t.Run("Abbruch", func(t *testing.T) {
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		req := f.request(nil, "projekt", "notiz.txt")
		res, _, _ := offerRunCopy(t, context.Background(), req, func(directOffer) directAnswer { return directAnswer{abort: true, plan: plan} })
		if !res.cancelled || res.files != 0 || len(res.copiedNames) != 0 {
			t.Errorf("Ergebnis %+v; erwartet abgebrochen ohne Kopie", res)
		}
		if dxHas(f.dstMem, "/srv/b/notiz.txt") || dxHas(f.dstMem, "/srv/b/projekt") {
			t.Errorf("trotz Abbruch am Ziel angelegt")
		}
		if n := len(f.src.callList()); n != 0 {
			t.Errorf("Serverbefehle %d, erwartet 0", n)
		}
		dxJobGone(t, f.srcMem, plan)
	})
	t.Run("unter der Schwelle", func(t *testing.T) {
		directPromptMinFiles = 6
		f := newDXFixture()
		req := f.request(nil, "projekt", "notiz.txt")
		res, offers, _ := offerRunCopy(t, context.Background(), req, nil)
		if len(offers) != 0 || res.directReason != directBelowThreshold || res.files != 5 || res.cancelled {
			t.Errorf("Angebote %v, Ergebnis %+v; erwartet kein Angebot, directBelowThreshold, 5 Dateien", offers, res)
		}
		if n := len(f.log.containing("Direktweg nicht angeboten")); n != 1 {
			t.Errorf("Logzeilen = %d, erwartet 1", n)
		}
	})
}

// ---------------------------------------------------------------------------
// Abbruch am Gate in der Oberfläche
// ---------------------------------------------------------------------------

// TestDirectEscWhileOfferInFlight prüft die Kreuzung von Esc und Angebot:
// Esc im Fortschritt, während das Angebot noch unterwegs ist (der Vorgang
// wartet schon am Gate, die Meldung ist noch nicht in der Oberfläche).
// Kommt sie an, startet KEINE Vorprüfung und kein Dialog - die Oberfläche
// antwortet mit Abbruch und wartet auf das Ergebnis „abgebrochen“. Kein
// Serverbefehl, nichts am Ziel.
func TestDirectEscWhileOfferInFlight(t *testing.T) {
	u := newDXUI(t, true)
	cmd := offerStart(t, u, "notiz.txt", "f5")
	events := u.m.fm.copy.events
	session := u.m.fm.session
	// Meldungen bis zum Angebot einspeisen; das Angebot selbst zurückhalten
	var offer fmCopyEventMsg
	deadline := time.After(10 * time.Second)
	for offer.event.directOffer == nil {
		select {
		case ev := <-events:
			msg := fmCopyEventMsg{session: session, event: ev}
			if ev.directOffer != nil {
				offer = msg
				break
			}
			if ev.result != nil {
				t.Fatalf("Vorgang endete ohne Angebot: %+v", ev.result)
			}
			updated, _ := u.m.Update(msg)
			u.m = updated.(AppModel)
		case <-deadline:
			t.Fatal("kein Angebot innerhalb von 10 s")
		}
	}
	_ = cmd
	if u.m.fm.dialog != fmDialogCopying {
		t.Fatalf("Dialog %v, erwartet Fortschritt", u.m.fm.dialog)
	}
	// Esc im Fortschritt
	u.key("esc")
	if !u.m.fm.copy.cancelling {
		t.Fatalf("Esc im Fortschritt setzte cancelling nicht")
	}
	checkBefore := u.m.fm.copy.directCheck
	updated, follow := u.m.Update(offer)
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || u.m.fm.copy.directCancel != nil || u.m.fm.copy.directCheck != checkBefore || follow == nil {
		t.Fatalf("nach dem Angebot: Dialog %v, Vorprüfung %v, Kommando %v; erwartet Fortschritt ohne Vorprüfung, Warten auf das Ergebnis",
			u.m.fm.dialog, u.m.fm.copy.directCancel != nil, follow != nil)
	}
	u.finish(t, follow)
	if u.m.fm.dialog != fmDialogNone || u.m.fm.message != u.m.tr(txtFMCopyCancelled) {
		t.Errorf("Dialog %v, Meldung %q; erwartet abgebrochen ohne Dialog", u.m.fm.dialog, u.m.fm.message)
	}
	if n := u.serverCalls(); n != 0 {
		t.Errorf("Serverbefehle %d, erwartet 0 (keine Vorprüfung nach Esc)", n)
	}
	if dxHas(u.dstMem, "/srv/b/notiz.txt") || !dxHas(u.srcMem, "/home/a/notiz.txt") {
		t.Errorf("Ziel hat die Datei (%v) oder die Quelle verlor sie (%v)", dxHas(u.dstMem, "/srv/b/notiz.txt"), !dxHas(u.srcMem, "/home/a/notiz.txt"))
	}
	log := u.logText()
	if strings.Contains(log, "Direktweg nicht angeboten") || strings.Contains(log, directReasonLog(directOK)) {
		t.Errorf("Log nennt eine Entscheidung, die nie fiel:\n%s", log)
	}
	u.clean()
}

// offerWaitResult liest den Ereigniskanal eines Kopiervorgangs bis zum
// Ergebnis (höchstens 5 s), auch nachdem die Oberfläche geschlossen wurde.
func offerWaitResult(t *testing.T, events <-chan copyEvent) copyResult {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.result != nil {
				return *ev.result
			}
		case <-deadline:
			t.Fatal("kein Ergebnis innerhalb von 5 s: der Vorgang hängt am Gate")
		}
	}
}

// TestDirectCloseFileManagerAtGate prüft das Schließen des Datei-Managers,
// solange der Vorgang am Gate wartet - im Wartedialog der Vorprüfung und im
// Risikohinweis: Der Vorgang endet als abgebrochen (hängt nicht am Gate),
// nichts wird kopiert, kein Befehl mit Agent, der Plan ist aufgeräumt
// (Auftragsordner gelöscht, eigene Verbindung zu).
//
// Hinweis: Dieser Weg ist per Taste NICHT erreichbar. Im Wartedialog und im
// Risikohinweis geht jede Taste an handleFMDirectKeys (nur j/y/n und q/Esc
// als Abbruch des Vorgangs); q und F10 schließen den Datei-Manager nur ohne
// offenen Dialog. Der Test ruft closeFileManager deshalb direkt auf und prüft
// nur die Absicherung: Käme das Schließen doch einmal von anderer Seite (z. B.
// ein Fehlerpfad), darf der Vorgang nicht ewig am Gate hängen und kein
// Auftragsordner oder Agent zurückbleiben.
func TestDirectCloseFileManagerAtGate(t *testing.T) {
	t.Run("Wartedialog", func(t *testing.T) {
		u := newDXUI(t, true)
		cmd := u.confirm(t, "notiz.txt", "f5")
		if u.m.fm.dialog != fmDialogDirectCheck || u.m.fm.copy.directGate == nil || cmd == nil {
			t.Fatalf("Dialog %v, Gate %v; erwartet Wartedialog mit Gate", u.m.fm.dialog, u.m.fm.copy.directGate != nil)
		}
		events := u.m.fm.copy.events
		u.m = u.m.closeFileManager()
		if u.m.state != ViewList {
			t.Errorf("Ansicht = %v, erwartet ViewList", u.m.state)
		}
		if res := offerWaitResult(t, events); !res.cancelled || res.files != 0 {
			t.Errorf("Ergebnis %+v, erwartet abgebrochen ohne Kopie", res)
		}
		// Das späte Ergebnis der Vorprüfung räumt sich selbst auf
		msg := cfExec(t, cmd).(fmDirectCheckedMsg)
		updated, _ := u.m.Update(msg)
		u.m = updated.(AppModel)
		u.clean()
		if n := len(u.own.rsyncCalls()); n != 0 || u.agentCalls() != 0 || dxHas(u.dstMem, "/srv/b/notiz.txt") {
			t.Errorf("rsync %d, Befehle mit Agent %d, Ziel %v; erwartet nichts", n, u.agentCalls(), dxHas(u.dstMem, "/srv/b/notiz.txt"))
		}
	})
	t.Run("Hinweis", func(t *testing.T) {
		u := newDXUI(t, true)
		u.toRisk(t, "notiz.txt", "f5")
		plan := u.m.fm.copy.directPlan
		if u.m.fm.copy.directGate == nil {
			t.Fatalf("kein Gate im Risikohinweis")
		}
		events := u.m.fm.copy.events
		u.m = u.m.closeFileManager()
		if u.m.state != ViewList {
			t.Errorf("Ansicht = %v, erwartet ViewList", u.m.state)
		}
		if res := offerWaitResult(t, events); !res.cancelled || res.files != 0 {
			t.Errorf("Ergebnis %+v, erwartet abgebrochen ohne Kopie", res)
		}
		u.clean()
		dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
		if dxHas(u.srcMem, plan.jobDir) {
			t.Errorf("Auftragsordner %s existiert noch", plan.jobDir)
		}
		if n := len(u.own.rsyncCalls()); n != 0 || u.agentCalls() != 0 || dxHas(u.dstMem, "/srv/b/notiz.txt") {
			t.Errorf("rsync %d, Befehle mit Agent %d, Ziel %v; erwartet nichts", n, u.agentCalls(), dxHas(u.dstMem, "/srv/b/notiz.txt"))
		}
	})
}

// TestDirectMoveQuitAtRiskKeepsSource prüft F6 über der Schwelle (Ordner mit
// 4 Dateien und einem Symlink, Schwelle 3): q und Esc im Risikohinweis
// brechen ab. Die Quelle ist vollständig (nichts gelöscht, nichts
// verschoben), am Ziel liegt nichts, die Meldung ist „Verschieben
// abgebrochen“, kein Befehl mit Agent. Das Löschen der Quelle beim Verschieben
// gäbe es erst nach erfolgreicher Kopie.
func TestDirectMoveQuitAtRiskKeepsSource(t *testing.T) {
	for _, key := range []string{"q", "esc"} {
		t.Run(key, func(t *testing.T) {
			u := newDXUI(t, true)
			directPromptMinFiles = 3
			u.toRisk(t, "projekt", "f6")
			if len(u.m.fm.copy.names) != 1 || !u.m.fm.copy.move {
				t.Fatalf("Auftrag %v, move=%v; erwartet projekt verschieben", u.m.fm.copy.names, u.m.fm.copy.move)
			}
			cmd := u.key(key)
			if cmd == nil {
				t.Fatalf("Abbruch ohne Warten auf das Ergebnis")
			}
			u.finish(t, cmd)
			if u.m.fm.message != u.m.tr(txtFMMoveCancelled) {
				t.Errorf("Meldung = %q, erwartet %q", u.m.fm.message, u.m.tr(txtFMMoveCancelled))
			}
			for _, p := range []string{"/home/a/projekt", "/home/a/projekt/main.go", "/home/a/projekt/run.sh", "/home/a/projekt/lib/x.go", "/home/a/projekt/aktuell", "/home/a/notiz.txt"} {
				if !dxHas(u.srcMem, p) {
					t.Errorf("Quelle verlor %s", p)
				}
			}
			if dxHas(u.dstMem, "/srv/b/projekt") {
				t.Errorf("Ziel hat projekt trotz Abbruch")
			}
			if u.agentCalls() != 0 || len(u.own.rsyncCalls()) != 0 {
				t.Errorf("Befehle mit Agent %d, rsync %d; erwartet 0", u.agentCalls(), len(u.own.rsyncCalls()))
			}
			u.clean()
			dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
		})
	}
}

// ---------------------------------------------------------------------------
// Zählung nur der Einträge, die wirklich direkt gingen (Review-Fund Build 95)
// ---------------------------------------------------------------------------

// offerTree liefert einen obersten Eintrag top (Verzeichnis) mit n regulären
// Dateien der Größe size darunter (top/f00000 ...), in Erfassungsreihenfolge.
func offerTree(top string, n int, size int64) []copyNode {
	nodes := make([]copyNode, 0, n+1)
	nodes = append(nodes, copyNode{rel: top, top: top, info: offerInfo{mode: fs.ModeDir | 0o755, size: 4096}})
	for i := 0; i < n; i++ {
		nodes = append(nodes, copyNode{rel: fmt.Sprintf("%s/f%05d", top, i), top: top, info: offerInfo{mode: 0o644, size: size}})
	}
	return nodes
}

// offerFile liefert einen obersten Eintrag, der selbst eine Datei (oder ein
// anderer Nicht-Verzeichnistyp) ist.
func offerFile(name string, mode fs.FileMode, size int64) copyNode {
	return copyNode{rel: name, top: name, info: offerInfo{mode: mode, size: size}}
}

// dstMem liefert das Ziel des Aufbaus (ein memFS, vom Aufbau angelegt).
func (h *offerHarness) dstMem() *memFS { return h.run.req.dst.(*memFS) }

// offerLstatFS ist ein Ziel, dessen Lstat für bestimmte Pfade scheitert oder
// blockiert (der Rest geht an das memFS dahinter).
type offerLstatFS struct {
	*memFS
	// fail - Fehler für Lstat auf diesen Pfad (nil = kein Fehler); gilt für
	// alle Pfade, wenn path leer ist
	fail error
	// path - betroffener Pfad ("" = alle)
	path string
	// block - wenn gesetzt, meldet Lstat auf path den Eintritt (entered) und
	// wartet dann auf release (nie ohne Ende: Aufrufer schließt release)
	block   bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

// Lstat liefert den Fehler bzw. blockiert wie eingestellt, sonst das memFS.
func (f *offerLstatFS) Lstat(p string) (os.FileInfo, error) {
	if f.path == "" || p == f.path {
		if f.block {
			f.once.Do(func() { close(f.entered) })
			<-f.release
		}
		if f.fail != nil {
			return nil, f.fail
		}
	}
	return f.memFS.Lstat(p)
}

// TestDirectOfferExistingTargetUI prüft den Fall des Review-Funds im ganzen
// Ablauf der Oberfläche (Server 1 -> Server 2, Schwelle 1 Datei / 1 Byte): Das
// oberste Ziel "projekt" existiert am Ziel schon (leerer Ordner), also gäbe
// es keine Datei, die direkt ginge. Erwartet: weder Wartedialog noch
// Risikohinweis, kein Angebot, kein Serverbefehl (keine Vorprüfung, kein
// Agent), GENAU EINE Logzeile "Direktweg nicht angeboten" mit "0 neue Ziele",
// Grund directBelowThreshold - und die Dateien kommen über lokal am Ziel an.
// Vorher fragte die Oberfläche hier nach dem Direktweg, obwohl nach "j" alles
// über lokal lief.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectOfferExistingTargetUI(t *testing.T) {
	u := newDXUI(t, true)
	u.srcMem.addFile("/home/a/projekt/a", "hallo", 0o644, copyTestTime)
	u.dstMem.addDir("/srv/b/projekt", 0o755)
	tr := offerDrive(t, u, offerStart(t, u, "projekt", "f5"))
	if tr.dialogs[fmDialogDirectCheck] || tr.dialogs[fmDialogDirectRisk] {
		t.Errorf("Dialoge %v; erwartet nie Warte- oder Risikodialog bei vorhandenem Ziel", tr.dialogs)
	}
	if u.m.fm.dialog != fmDialogNone || len(tr.results) != 1 {
		t.Fatalf("Dialog %v, Ergebnisse %d; erwartet Ende ohne Dialog", u.m.fm.dialog, len(tr.results))
	}
	if len(tr.offers) != 0 {
		t.Errorf("Angebote %v, erwartet keines", tr.offers)
	}
	if n := u.serverCalls(); n != 0 || u.agentCalls() != 0 {
		t.Errorf("Serverbefehle %d (mit Agent %d), erwartet 0", n, u.agentCalls())
	}
	log := u.logText()
	if n := strings.Count(log, "Direktweg nicht angeboten"); n != 1 {
		t.Errorf("Logzeilen „Direktweg nicht angeboten“ = %d, erwartet genau 1:\n%s", n, log)
	}
	if !strings.Contains(log, "0 neue Ziele") {
		t.Errorf("Log ohne „0 neue Ziele“:\n%s", log)
	}
	if res := tr.results[0]; res.directReason != directBelowThreshold || res.directFiles != 0 {
		t.Errorf("Ergebnis directReason=%v directFiles=%d, erwartet directBelowThreshold/0", res.directReason, res.directFiles)
	}
	if got, ok := u.dstMem.content("/srv/b/projekt/a"); !ok || got != "hallo" {
		t.Errorf("projekt/a am Ziel = %q (da: %v), erwartet hallo über lokal", got, ok)
	}
}

// TestDirectOfferSmallNewPartStaysBelow prüft die Zählung am Beispiel aus
// dem Review: Der Auftrag hat ein vorhandenes Ziel "alt" mit 20.000 Dateien
// zu je 1 MiB (20 GiB, würde die Schwelle weit überschreiten) und ein neues
// Ziel "neu" mit 3 Dateien zu je 5 Bytes. Standardschwelle: Nur der neue Teil
// zählt, also kein Angebot, directBelowThreshold, GENAU EINE Logzeile mit
// "3 Dateien, 15 Bytes für den Direktweg", directOffered bleibt nil (nichts
// gemerkt, weil nichts angeboten wurde), das Gate bleibt unberührt, alle
// Knoten gehen über lokal weiter. Mutant "Zählung über alle Einträge"
// scheitert hier.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectOfferSmallNewPartStaysBelow(t *testing.T) {
	offerDefaults(t)
	h := newOfferHarness(t, 4)
	h.dstMem().addDir("/srv/b/alt", 0o755)
	nodes := append(offerTree("alt", 20000, 1<<20), offerTree("neu", 3, 5)...)
	if got := h.result(t, h.await(nodes)); len(got) != len(nodes) {
		t.Errorf("Rückgabe %d Knoten, erwartet alle %d (über lokal)", len(got), len(nodes))
	}
	h.noOffer(t)
	if h.run.result.directReason != directBelowThreshold || h.run.result.cancelled {
		t.Errorf("directReason=%v cancelled=%v, erwartet directBelowThreshold ohne Abbruch", h.run.result.directReason, h.run.result.cancelled)
	}
	lines := h.log.containing("Direktweg nicht angeboten")
	if len(lines) != 1 || !strings.Contains(lines[0], "3 Dateien, 15 Bytes für den Direktweg") {
		t.Errorf("Logzeilen %v, erwartet genau eine mit „3 Dateien, 15 Bytes für den Direktweg“", lines)
	}
	if len(h.log.all()) != 1 {
		t.Errorf("Log %v, erwartet nur diese eine Zeile", h.log.all())
	}
	if h.run.directOffered != nil || len(h.gate) != 0 {
		t.Errorf("directOffered=%v, Gate belegt %d; erwartet nichts gemerkt, Gate unberührt", h.run.directOffered, len(h.gate))
	}
}

// TestDirectOfferLargeNewPartIsOffered prüft das Gegenstück bei
// Standardschwelle: "alt" (vorhanden) hat 500 Dateien zu 7 Bytes, "neu" hat
// 10.000 Dateien zu 2 Bytes. Gezählt werden nur die neuen: Angebot mit
// 10.000 Dateien und 20.000 Bytes (nicht 10.500 / 23.500), directOffered
// merkt genau {"neu"} (runDirect nimmt später nur das), keine Logzeile.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectOfferLargeNewPartIsOffered(t *testing.T) {
	offerDefaults(t)
	h := newOfferHarness(t, 4)
	h.dstMem().addDir("/srv/b/alt", 0o755)
	nodes := append(offerTree("alt", 500, 7), offerTree("neu", 10000, 2)...)
	done := h.await(nodes)
	if got := h.offer(t); got != (directOffer{files: 10000, bytes: 20000}) {
		t.Errorf("Angebot = %+v, erwartet 10000 Dateien / 20000 Bytes (nur das neue Ziel)", got)
	}
	h.gate <- directAnswer{}
	if got := h.result(t, done); len(got) != len(nodes) {
		t.Errorf("Rückgabe %d Knoten, erwartet alle %d", len(got), len(nodes))
	}
	if off := h.run.directOffered; len(off) != 1 || !off["neu"] {
		t.Errorf("directOffered = %v, erwartet genau {neu}", off)
	}
	if lines := h.log.containing("nicht angeboten"); len(lines) != 0 {
		t.Errorf("Logzeile trotz Angebot: %v", lines)
	}
}

// TestDirectOfferLstatErrorIsNoCandidate prüft Fehler bei der Zielabfrage
// (Schwelle 1/1): Scheitert Lstat am Ziel mit etwas anderem als "nicht
// vorhanden" (keine Rechte, E/A-Fehler, Verbindung weg), gilt das Ziel als
// nicht prüfbar und damit NICHT als frei - sonst legte der Direktweg dort
// etwas an, dessen Zustand unbekannt ist. Erwartet: kein Angebot,
// directBelowThreshold, GENAU EINE Logzeile "0 neue Ziele (1 oberste
// Einträge ...", alle Knoten gehen über lokal weiter, directOffered nil.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectOfferLstatErrorIsNoCandidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"keine Rechte", fs.ErrPermission},
		{"E/A-Fehler", errors.New("input/output error")},
		{"Verbindung weg", errConnectionLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offerDefaults(t)
			directPromptMinFiles, directPromptMinBytes = 1, 1
			h := newOfferHarness(t, 4)
			h.run.req.dst = &offerLstatFS{memFS: newMemFS("/srv/b"), fail: tc.err}
			nodes := offerTree("projekt", 3, 5)
			if got := h.result(t, h.await(nodes)); len(got) != len(nodes) {
				t.Errorf("Rückgabe %d Knoten, erwartet alle %d", len(got), len(nodes))
			}
			h.noOffer(t)
			if h.run.result.directReason != directBelowThreshold {
				t.Errorf("directReason = %v, erwartet directBelowThreshold", h.run.result.directReason)
			}
			lines := h.log.containing("Direktweg nicht angeboten")
			if len(lines) != 1 || !strings.Contains(lines[0], "0 neue Ziele") || !strings.Contains(lines[0], "1 oberste Einträge") {
				t.Errorf("Logzeilen %v, erwartet genau eine mit „0 neue Ziele“ und „1 oberste Einträge“", lines)
			}
			if h.run.directOffered != nil || len(h.gate) != 0 {
				t.Errorf("directOffered=%v, Gate belegt %d; erwartet nichts gemerkt", h.run.directOffered, len(h.gate))
			}
		})
	}
}

// TestDirectCandidateSizeExclusions prüft directCandidateSize mit allen
// Ausschlüssen auf einmal. Kandidaten sind alle obersten Namen außer "e":
//   - README und readme (Fold-Kollision, beide zählen nicht),
//   - Pipe und Gerät (rsync -rlpt überträgt sie nicht),
//   - Symlink mit Größe 50 (Datei mit 0 Bytes),
//   - reguläre Datei mit 7 Bytes,
//   - Datei mit negativer Größe (Datei, 0 Bytes),
//   - "e" ist kein Kandidat (Ziel vorhanden).
//
// Erwartet 3 Dateien / 7 Bytes. Ohne Kandidaten (nil und leere Karte) 0 / 0.
// directJobSize derselben Knoten zählt dagegen ALLES: 8 Dateien / 1207 Bytes
// - es ist nicht die Schwellenzählung.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectCandidateSizeExclusions(t *testing.T) {
	nodes := []copyNode{
		offerFile("README", 0o644, 500),
		offerFile("readme", 0o644, 600),
		offerFile("pipe", fs.ModeNamedPipe|0o644, 11),
		offerFile("dev", fs.ModeDevice|fs.ModeCharDevice|0o600, 22),
		offerFile("link", fs.ModeSymlink|0o777, 50),
		offerFile("ok", 0o644, 7),
		offerFile("neg", 0o644, -9),
		offerFile("e", 0o644, 100),
	}
	candidates := map[string]bool{}
	for _, n := range nodes {
		if n.top != "e" {
			candidates[n.top] = true
		}
	}
	if files, bytes := directCandidateSize(nodes, candidates); files != 3 || bytes != 7 {
		t.Errorf("directCandidateSize = %d Dateien / %d Bytes, erwartet 3 / 7", files, bytes)
	}
	for name, empty := range map[string]map[string]bool{"nil": nil, "leer": {}} {
		if files, bytes := directCandidateSize(nodes, empty); files != 0 || bytes != 0 {
			t.Errorf("Kandidaten %s: %d / %d, erwartet 0 / 0", name, files, bytes)
		}
	}
	if files, bytes := directJobSize(nodes); files != 8 || bytes != 1207 {
		t.Errorf("directJobSize = %d / %d, erwartet 8 / 1207 (zählt alles)", files, bytes)
	}
}

// TestDirectCandidateSizeCollisionSubtrees prüft die Ausschlüsse im
// Unterbaum eines Kandidaten: Kollidierende Verzeichnisse "Dir" und "dir"
// samt Inhalt zählen nicht; im Kandidaten "ok" fallen die Paare X/x und das
// Kelvin-Zeichen (U+212A) gegen k heraus, Socket und Verzeichnisse zählen
// nicht, Symlink und reguläre Dateien zählen. Erwartet 3 Dateien (c, link,
// sub/d) / 8 Bytes. Sonst würde rsync -r die Kollision doch mitnehmen und
// die Schwelle an etwas gemessen, das nie direkt geht.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectCandidateSizeCollisionSubtrees(t *testing.T) {
	sub := func(top, rel string, mode fs.FileMode, size int64) copyNode {
		return copyNode{rel: rel, top: top, info: offerInfo{mode: mode, size: size}}
	}
	dir := fs.ModeDir | 0o755
	nodes := []copyNode{
		sub("Dir", "Dir", dir, 0), sub("Dir", "Dir/a", 0o644, 10),
		sub("dir", "dir", dir, 0), sub("dir", "dir/b", 0o644, 20),
		sub("ok", "ok", dir, 0),
		sub("ok", "ok/c", 0o644, 5),
		sub("ok", "ok/sock", fs.ModeSocket|0o644, 4),
		sub("ok", "ok/link", fs.ModeSymlink|0o777, 99),
		sub("ok", "ok/sub", dir, 0),
		sub("ok", "ok/sub/d", 0o644, 3),
		sub("ok", "ok/X", 0o644, 1),
		sub("ok", "ok/x", 0o644, 2),
		sub("ok", "ok/K1", 0o644, 4),
		sub("ok", "ok/k1", 0o644, 8),
	}
	candidates := map[string]bool{"Dir": true, "dir": true, "ok": true}
	if files, bytes := directCandidateSize(nodes, candidates); files != 3 || bytes != 8 {
		t.Errorf("directCandidateSize = %d Dateien / %d Bytes, erwartet 3 / 8", files, bytes)
	}
}

// TestDirectIntersect prüft die Schnittmenge aus Angebot und erneuter Prüfung
// (Build 95): Ohne Angebot (nil) bleibt die aktuelle Menge unverändert; mit
// Angebot bleibt nur, was in beiden steht ({a,b} und {b,c} ergeben {b});
// eine leere (nicht nil) Angebotsmenge leert alles - "kein Angebotenes
// Ziel", nicht "kein Angebot"; nichts Aktuelles ergibt nichts; ohne
// Gemeinsames bleibt nichts. Das Angebot wird nie erweitert.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectIntersect(t *testing.T) {
	set := func(names ...string) map[string]bool {
		out := map[string]bool{}
		for _, n := range names {
			out[n] = true
		}
		return out
	}
	for _, tc := range []struct {
		name           string
		current, offer map[string]bool
		want           map[string]bool
	}{
		{"nil: unverändert", set("a", "b"), nil, set("a", "b")},
		{"Schnitt", set("a", "b"), set("b", "c"), set("b")},
		{"leere Angebotsmenge leert", set("a", "b"), map[string]bool{}, set()},
		{"nichts Aktuelles", set(), set("a"), set()},
		{"nichts Gemeinsames", set("a"), set("b"), set()},
		{"Angebot größer erweitert nicht", set("a"), set("a", "b", "c"), set("a")},
		{"gleich", set("a", "b"), set("a", "b"), set("a", "b")},
	} {
		got := directIntersect(tc.current, tc.offer)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v, erwartet %v", tc.name, got, tc.want)
			continue
		}
		for n := range tc.want {
			if !got[n] {
				t.Errorf("%s: %v, erwartet %v", tc.name, got, tc.want)
			}
		}
	}
}

// TestDirectRunCopyTargetVanishesAfterOffer prüft im ganzen Kopiervorgang
// (runCopy, Gate): "notiz.txt" existiert beim Angebot am Ziel, "projekt" nicht
// (Schwelle 4 Dateien: das Angebot nennt 4 Dateien, die nur von "projekt"
// kommen). Zwischen Angebot und "j" verschwindet "notiz.txt" am Ziel. Der
// Nutzer stimmte nur dem angezeigten Umfang zu: runDirect nimmt nur die
// Schnittmenge, also geht "notiz.txt" NICHT direkt (nicht in der rsync-Liste,
// directFiles 4), sondern über lokal und kommt trotzdem an. Gegenprobe ohne
// Schnittmenge (Mutant): rsync bekäme auch "notiz.txt". Der zweite Fall
// kehrt es um: entsteht "projekt" erst nach dem Angebot, geht nur noch
// "notiz.txt" direkt (1 Datei), "projekt" läuft über lokal und kommt an.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectRunCopyTargetVanishesAfterOffer(t *testing.T) {
	t.Run("Ziel verschwindet", func(t *testing.T) {
		offerDefaults(t)
		directPromptMinFiles = 4
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		f.dstMem.addFile("/srv/b/notiz.txt", "alt", 0o644, copyTestTime)
		req := f.request(nil, "projekt", "notiz.txt")
		res, offers, _ := offerRunCopy(t, context.Background(), req, func(directOffer) directAnswer {
			f.dstMem.mu.Lock()
			delete(f.dstMem.nodes, "/srv/b/notiz.txt")
			f.dstMem.mu.Unlock()
			return directAnswer{plan: plan}
		})
		if len(offers) != 1 || offers[0].files != 4 || offers[0].bytes != 22 {
			t.Errorf("Angebote %+v, erwartet eines mit 4 Dateien / 22 Bytes (ohne notiz.txt)", offers)
		}
		calls := f.src.rsyncCalls()
		if len(calls) != 1 {
			t.Fatalf("rsync-Aufrufe = %d, erwartet 1", len(calls))
		}
		for _, name := range calls[0].list {
			if strings.Contains(name, "notiz") {
				t.Errorf("rsync-Liste enthält %q, erwartet notiz.txt nur über lokal", name)
			}
		}
		if res.cancelled || len(res.failures) != 0 || res.directFiles != 4 {
			t.Errorf("Ergebnis %+v; erwartet 4 Dateien direkt (nicht 5), kein Fehler", res)
		}
		if got, ok := f.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
			t.Errorf("notiz.txt am Ziel = %q (da: %v), erwartet hallo über lokal", got, ok)
		}
		dxJobGone(t, f.srcMem, plan)
	})
	t.Run("Ziel entsteht", func(t *testing.T) {
		offerDefaults(t)
		directPromptMinFiles = 4
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		req := f.request(nil, "projekt", "notiz.txt")
		res, offers, _ := offerRunCopy(t, context.Background(), req, func(directOffer) directAnswer {
			f.dstMem.mu.Lock()
			f.dstMem.addDir("/srv/b/projekt", 0o755)
			f.dstMem.mu.Unlock()
			return directAnswer{plan: plan}
		})
		if len(offers) != 1 {
			t.Fatalf("Angebote %+v, erwartet eines", offers)
		}
		calls := f.src.rsyncCalls()
		if len(calls) != 1 {
			t.Fatalf("rsync-Aufrufe = %d, erwartet 1 (nur für notiz.txt)", len(calls))
		}
		for _, name := range calls[0].list {
			if strings.Contains(name, "projekt") {
				t.Errorf("rsync-Liste enthält %q, erwartet projekt nur über lokal (Ziel entstand nach dem Angebot)", name)
			}
		}
		if res.cancelled || len(res.failures) != 0 || res.directFiles != 1 {
			t.Errorf("Ergebnis %+v; erwartet nur notiz.txt direkt (1 Datei), kein Fehler", res)
		}
		if got, ok := f.dstMem.content("/srv/b/projekt/main.go"); !ok || got != "package main" {
			t.Errorf("projekt/main.go am Ziel = %q (da: %v), erwartet über lokal", got, ok)
		}
		dxJobGone(t, f.srcMem, plan)
	})
}

// TestDirectEscDuringCandidateCheck prüft Esc, während die Zielabfrage
// (directCandidates) noch läuft: Der Lstat am Ziel blockiert (langsamer
// Server), der Kontext wird abgebrochen. Erwartet:
//   - awaitDirect (allein): kein Angebot, kein Grund, keine Logzeile,
//     nichts gemerkt, Gate unberührt - es fiel keine Entscheidung;
//   - runCopy im Ganzen: kein Angebot, Ergebnis abgebrochen, keine Logzeile
//     "Direktweg nicht angeboten" (der Abbruch ist keine Schwellenentscheidung),
//     nichts am Ziel angelegt.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestDirectEscDuringCandidateCheck(t *testing.T) {
	waitEntered := func(t *testing.T, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("Lstat am Ziel wurde nie aufgerufen")
		}
	}
	t.Run("awaitDirect", func(t *testing.T) {
		offerDefaults(t)
		directPromptMinFiles, directPromptMinBytes = 1, 1
		h := newOfferHarness(t, 4)
		blocker := &offerLstatFS{memFS: newMemFS("/srv/b"), path: "/srv/b/projekt", block: true,
			entered: make(chan struct{}), release: make(chan struct{})}
		h.run.req.dst = blocker
		done := h.await(offerTree("projekt", 3, 5))
		waitEntered(t, blocker.entered)
		h.cancel()
		close(blocker.release)
		h.result(t, done)
		h.noOffer(t)
		if h.run.result.directReason != directOK || len(h.log.all()) != 0 || h.run.directOffered != nil || len(h.gate) != 0 {
			t.Errorf("Grund %v, Log %v, directOffered %v, Gate %d; erwartet keine Entscheidung",
				h.run.result.directReason, h.log.all(), h.run.directOffered, len(h.gate))
		}
	})
	t.Run("runCopy", func(t *testing.T) {
		offerDefaults(t)
		directPromptMinFiles, directPromptMinBytes = 1, 1
		f := newDXFixture()
		blocker := &offerLstatFS{memFS: f.dstMem, path: "/srv/b/projekt", block: true,
			entered: make(chan struct{}), release: make(chan struct{})}
		req := f.request(nil, "projekt")
		req.dst = blocker
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-blocker.entered
			cancel()
			close(blocker.release)
		}()
		res, offers, gate := offerRunCopy(t, ctx, req, nil)
		if len(offers) != 0 || len(gate) != 0 {
			t.Errorf("Angebote %v, Gate %d; erwartet nichts", offers, len(gate))
		}
		if !res.cancelled || res.files != 0 {
			t.Errorf("Ergebnis %+v; erwartet abgebrochen ohne Kopie", res)
		}
		if lines := f.log.containing("Direktweg nicht angeboten"); len(lines) != 0 {
			t.Errorf("Logzeilen %v, erwartet keine (Abbruch ist keine Schwellenentscheidung)", lines)
		}
		if dxHas(f.dstMem, "/srv/b/projekt") {
			t.Errorf("trotz Abbruch am Ziel angelegt")
		}
	})
}

// TestCopyTally prüft die gemeinsame Zählung (assemble und Schwelle) mit den
// Regeln, die assemble schon vorher hatte: Verzeichnisse zählen nicht,
// Symlinks, Geräte, Pipes und Sockets als Datei mit 0 Bytes, Bytes nur für
// reguläre Dateien, negative Servergrößen als 0, Summen sättigen bei
// MaxInt64 (satAdd) statt überzulaufen, fehlende Angaben (nil) werden
// übersprungen. Mehrere add-Aufrufe summieren sich.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:15
func TestCopyTally(t *testing.T) {
	dir := offerInfo{mode: fs.ModeDir | 0o755, size: 4096}
	file := func(size int64) offerInfo { return offerInfo{mode: 0o644, size: size} }
	for _, tc := range []struct {
		name  string
		infos []os.FileInfo
		files int
		bytes int64
	}{
		{"leer", nil, 0, 0},
		{"Verzeichnis zählt nicht", []os.FileInfo{dir, dir}, 0, 0},
		{"Verzeichnis mit riesiger Größe", []os.FileInfo{offerInfo{mode: fs.ModeDir, size: math.MaxInt64}}, 0, 0},
		{"Datei", []os.FileInfo{file(10)}, 1, 10},
		{"Symlink: Datei ohne Bytes", []os.FileInfo{offerInfo{mode: fs.ModeSymlink | 0o777, size: 99}}, 1, 0},
		{"Pipe, Gerät, Socket: Dateien ohne Bytes", []os.FileInfo{
			offerInfo{mode: fs.ModeNamedPipe, size: 5}, offerInfo{mode: fs.ModeDevice, size: 6}, offerInfo{mode: fs.ModeSocket, size: 7}}, 3, 0},
		{"negative Größe: Datei, 0 Bytes", []os.FileInfo{file(-5), file(3)}, 2, 3},
		{"nur MinInt64", []os.FileInfo{file(math.MinInt64)}, 1, 0},
		{"zweimal MaxInt64 sättigt", []os.FileInfo{file(math.MaxInt64), file(math.MaxInt64)}, 2, math.MaxInt64},
		{"MaxInt64 plus 1 sättigt", []os.FileInfo{file(math.MaxInt64), file(1)}, 2, math.MaxInt64},
		{"nil wird übersprungen", []os.FileInfo{nil, file(4), nil}, 1, 4},
		{"Mischung", []os.FileInfo{dir, file(1), offerInfo{mode: fs.ModeSymlink, size: 50}, file(2), dir, file(-1)}, 4, 3},
	} {
		var tally copyTally
		for _, info := range tc.infos {
			tally.add(info)
		}
		if tally.files != tc.files || tally.bytes != tc.bytes {
			t.Errorf("%s: %d Dateien / %d Bytes, erwartet %d / %d", tc.name, tally.files, tally.bytes, tc.files, tc.bytes)
		}
	}
}
