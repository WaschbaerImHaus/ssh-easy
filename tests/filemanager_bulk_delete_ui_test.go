// Paket main - Tests: Oberfläche von F8 mit rm auf dem Server (Build 92)
//
// Solange rm auf dem Server läuft, zeigt der Löschdialog statt der Zahl nur
// den Zustand ("Löscht auf dem Server …"); danach lautet die Meldung "Auf dem
// Server gelöscht" (rm zählt nicht, die Zahl aller Einträge ist unbekannt). Ohne
// rm bleibt alles wie bisher ("%d Einträge gelöscht"). Der Dialog füllt in jeder
// Größe, jedem Farbmodus und jeder Sprache genau den Bildschirm.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:03
package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// openBulkManager öffnet den Datei-Manager mit zwei beliebigen Dateisystemen
// (links Quelle, rechts Ziel) wie openCopyManager.
func openBulkManager(t *testing.T, src, dst remoteFS) AppModel {
	t.Helper()
	m := newListTestModel(t, "Links", "Rechts")
	m.connections[1].Host = "10.0.0.2"
	m.fmConnect = func(conn Connection, password string) (remoteFS, error) {
		if conn.Name == "Links" {
			return src, nil
		}
		return dst, nil
	}
	m.termWidth, m.termHeight = 100, 30
	m = openPick(t, m)
	m = pickSide(t, m, "Links")
	m = pickSide(t, m, "Rechts")
	if m.state != ViewFileManager {
		t.Fatalf("state = %v (%q)", m.state, m.fm.message)
	}
	return m
}

// TestBulkDeleteDialogBusyLineAndDoneMessage - Der ganze Ablauf in der
// Oberfläche, in Deutsch und Englisch: Während rm läuft (der Fake hält an), zeigt
// der Dialog "Löscht auf dem Server …" und nicht die Zahl "0 gelöscht"; der Text
// kommt aus m.tr. Nach rm erscheint "Auf dem Server gelöscht", der Dialog ist zu,
// die Einträge sind aus dem Fenster verschwunden.
func TestBulkDeleteDialogBusyLineAndDoneMessage(t *testing.T) {
	for _, c := range []struct {
		lang       Language
		busy, done string
	}{
		{LangDeutsch, "Löscht auf dem Server …", "Auf dem Server gelöscht"},
		{LangEnglish, "Deleting on the server …", "Deleted on the server"},
	} {
		t.Run(string(c.lang), func(t *testing.T) {
			src := bulkDeleteSource()
			b := newBulkFS(src)
			started, release := make(chan struct{}), make(chan struct{})
			// Der Fake darf mehrfach laufen (Vorab-Lauf, echter Lauf): ein zweites
			// close auf started wäre eine Panik, die den ganzen Testlauf beendet
			var startedOnce sync.Once
			b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
				if len(paths) == 1 {
					// Vorab-Lauf (nur die Prüfdatei) gelingt sofort
					return b.emulate(cmd, paths)
				}
				startedOnce.Do(func() { close(started) })
				<-release
				return b.emulate(cmd, paths)
			}
			m := openBulkManager(t, b, newMemFS("/srv/b"))
			m.language = c.lang
			if m.tr(txtFMDeleteServerBusy) != c.busy || m.tr(txtFMDeleteDoneServer) != c.done {
				t.Fatalf("Texte = %q / %q, erwartet %q / %q", m.tr(txtFMDeleteServerBusy), m.tr(txtFMDeleteDoneServer), c.busy, c.done)
			}
			m = cursorTo(t, m, "projekt")
			m = pressRun(t, m, "f8")
			updated, cmd := m.Update(keyMsgFor("j"))
			m = updated.(AppModel)
			if m.fm.dialog != fmDialogDeleting || cmd == nil {
				t.Fatalf("Dialog %v, Kommando %v", m.fm.dialog, cmd != nil)
			}
			<-started
			// Erste Meldung: rm läuft
			updated, cmd = m.Update(cmd())
			m = updated.(AppModel)
			if !m.fm.del.progress.serverBusy {
				t.Fatal("Fortschritt ohne serverBusy, obwohl rm läuft")
			}
			view := stripANSI(m.View())
			if !strings.Contains(view, c.busy) {
				t.Errorf("Dialog ohne %q:\n%s", c.busy, view)
			}
			if zero := fmt.Sprintf(m.tr(txtFMDeleteProgress), 0); strings.Contains(view, zero) {
				t.Errorf("Dialog zeigt eine Zahl (%q), obwohl rm nicht zählt", zero)
			}
			assertScreenSize(t, m)
			close(release)
			m = runCmd(t, m, cmd)
			if m.fm.dialog != fmDialogNone {
				t.Errorf("Dialog %v nach dem Ende", m.fm.dialog)
			}
			if m.fm.message != c.done {
				t.Errorf("Meldung = %q, erwartet %q", m.fm.message, c.done)
			}
			if m.fm.del.progress.serverBusy && strings.Contains(stripANSI(m.View()), c.busy) {
				t.Error("Zustandszeile nach dem Löschen noch sichtbar")
			}
			if src.node("/home/a/projekt") != nil {
				t.Error("Projekt nicht gelöscht")
			}
			for _, e := range m.fm.panels[0].entries {
				if e.name == "projekt" {
					t.Error("Projekt noch im Fenster")
				}
			}
		})
	}
}

// TestBulkDeleteDialogWithoutBulkKeepsCount - Ohne rm (Fake ohne Massenbefehle
// oder rm nicht frei) bleibt die Meldung "%d Einträge gelöscht" und der Dialog
// zeigt nie die Zustandszeile des Servers. Auch das Gegenstück: rm hat einen
// Eintrag gelöscht, ein anderer scheitert (noRemove) - dann zählt die
// Fehlermeldung, nicht "Auf dem Server gelöscht".
func TestBulkDeleteDialogWithoutBulkKeepsCount(t *testing.T) {
	del := func(t *testing.T, m AppModel, names ...string) AppModel {
		t.Helper()
		for _, n := range names {
			m = cursorTo(t, m, n)
			m = pressRun(t, m, "insert")
		}
		m = pressRun(t, m, "f8")
		return pressRun(t, m, "j")
	}
	for _, lang := range []Language{LangDeutsch, LangEnglish} {
		t.Run("ohne Bündel "+string(lang), func(t *testing.T) {
			m := openCopyManager(t, bulkDeleteSource(), newMemFS("/srv/b"))
			m.language = lang
			m = del(t, m, "projekt", "notiz.txt")
			if want := fmt.Sprintf(m.tr(txtFMDeleteDone), 7); m.fm.message != want {
				t.Errorf("Meldung = %q, erwartet %q", m.fm.message, want)
			}
			if m.fm.message == m.tr(txtFMDeleteDoneServer) {
				t.Error("Servertext ohne rm")
			}
		})
		t.Run("rm nicht frei "+string(lang), func(t *testing.T) {
			b := newBulkFS(bulkDeleteSource())
			b.avail = map[bulkCommand]bool{}
			m := openBulkManager(t, b, newMemFS("/srv/b"))
			m.language = lang
			m = del(t, m, "projekt", "notiz.txt")
			if want := fmt.Sprintf(m.tr(txtFMDeleteDone), 7); m.fm.message != want {
				t.Errorf("Meldung = %q, erwartet %q", m.fm.message, want)
			}
		})
	}
	t.Run("rm teilweise, Rest scheitert", func(t *testing.T) {
		src := bulkDeleteSource()
		src.noRemove["/home/a/notiz.txt"] = true
		b := newBulkFS(src)
		b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
			if len(paths) == 1 {
				// Vorab-Lauf (nur die Prüfdatei) gelingt
				return b.emulate(cmd, paths)
			}
			// Echter Lauf: nur der erste Eintrag und die Prüfdatei (letzter Pfad)
			_ = b.emulate(cmd, []string{paths[0], paths[len(paths)-1]})
			return errors.New("exit status 1")
		}
		m := openBulkManager(t, b, newMemFS("/srv/b"))
		m = del(t, m, "projekt", "notiz.txt")
		prefix := strings.SplitN(m.tr(txtFMDeleteErrors), "%", 2)[0]
		if !strings.HasPrefix(m.fm.message, prefix) || !strings.Contains(m.fm.message, "/home/a/notiz.txt") {
			t.Errorf("Meldung = %q, erwartet die Fehlermeldung", m.fm.message)
		}
		if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "notiz.txt" {
			t.Errorf("Markierungen = %q, erwartet notiz.txt", got)
		}
	})
}

// TestBulkDeleteDoneTextAllLanguages - fmDeleteDoneText und fmDeleteBusyLine in
// allen 41 Sprachen: Der Servertext ist nicht leer, hat keinen Platzhalter und
// ist nicht der unübersetzte Schlüssel; ohne rm steht die Zahl in der Meldung.
// Die Zustandszeile ist nie breiter als der Dialog (Randfall: winzige und
// riesige Innenbreite, breite Schriftzeichen) und bei Breite <= 0 leer.
func TestBulkDeleteDoneTextAllLanguages(t *testing.T) {
	m := newListTestModel(t, "Links")
	for _, opt := range AvailableLanguages {
		m.language = opt.Code
		server := m.fmDeleteDoneText(deleteResult{bulk: 1, deleted: 1})
		if server == "" || strings.Contains(server, "%") || server == string(txtFMDeleteDoneServer) || server != m.tr(txtFMDeleteDoneServer) {
			t.Errorf("%s: Servertext %q", opt.Code, server)
		}
		counted := m.fmDeleteDoneText(deleteResult{deleted: 12345})
		if !strings.Contains(counted, "12345") || counted == server {
			t.Errorf("%s: Meldung ohne rm %q", opt.Code, counted)
		}
		// Auch mit rm zählt bulk > 0 als Servertext, selbst wenn ein anderer Teil über SFTP lief
		if m.fmDeleteDoneText(deleteResult{bulk: 2, deleted: 9}) != server {
			t.Errorf("%s: bulk > 0 ohne Servertext", opt.Code)
		}
		for _, inner := range []int{-1, 0, 1, 2, 5, 10, 20, 40, 60, 200} {
			line := m.fmDeleteBusyLine(inner)
			if w := lipgloss.Width(line); w > max(inner, 0) {
				t.Errorf("%s: Zustandszeile %d breit bei Innenbreite %d: %q", opt.Code, w, inner, line)
			}
			if inner <= 0 && line != "" {
				t.Errorf("%s: Zeile %q bei Innenbreite %d", opt.Code, line, inner)
			}
		}
		if busy := m.tr(txtFMDeleteServerBusy); busy == "" || strings.Contains(busy, "%") || busy == string(txtFMDeleteServerBusy) {
			t.Errorf("%s: Zustandstext %q", opt.Code, busy)
		}
	}
}

// TestBulkDeleteDialogAllThemesSizesAndLanguages - Der Löschdialog mit der
// Zustandszeile füllt in jedem Farbmodus und jeder Größe (auch 40x12 und 20x8)
// genau den Bildschirm; ein sehr langer Pfad (auch mit breiten Zeichen) sprengt
// ihn nicht. In allen Sprachen bei 40x12, wo die Zeile am knappsten ist.
func TestBulkDeleteDialogAllThemesSizesAndLanguages(t *testing.T) {
	withColorProfile(t)
	m := openCopyManager(t, newCopySource(), newMemFS("/srv/b"))
	m.fm.dialog = fmDialogDeleting
	m.fm.del.progress = deleteProgress{serverBusy: true, current: "/home/a/" + strings.Repeat("tief/", 40) + strings.Repeat("\u4e2d", 30)}
	for theme := range fmThemes {
		m.fm.theme = theme
		for _, size := range [][2]int{{100, 30}, {80, 24}, {40, 12}, {20, 8}, {200, 60}} {
			m.termWidth, m.termHeight = size[0], size[1]
			assertScreenSize(t, m)
		}
	}
	m.termWidth, m.termHeight = 40, 12
	for _, opt := range AvailableLanguages {
		m.language = opt.Code
		assertScreenSize(t, m)
	}
	// Ohne serverBusy (heutiger Weg) bleibt es dabei
	m.fm.del.progress.serverBusy = false
	for _, size := range [][2]int{{100, 30}, {40, 12}, {20, 8}} {
		m.termWidth, m.termHeight = size[0], size[1]
		assertScreenSize(t, m)
	}
}
