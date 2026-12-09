// Paket main - Tests: Oberfläche zum Zeitstempel-Fix beim Kopieren (Build 94)
//
// Zu filemanager_mtime_test.go (Logik):
//   - Hinweis in der Ergebnismeldung, wenn das Ziel Zeit/Rechte verweigerte
//     (copyResult.attrFailures, Text txtFMCopyAttrFailed in allen 41 Sprachen)
//   - veraltete Fortschrittsmeldungen nach einer Rückfrage werden verworfen
//     (copyProgress.seq, handleFMCopyEvent)
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// mtFinish lässt den Datei-Manager ein Ergebnis abschließen und liefert die
// Meldung. Die Folgekommandos (Neu einlesen) werden nicht ausgeführt.
//
// @param t - Test
// @param lang - Sprache
// @param res - Ergebnis des Kopiervorgangs
// @return string - Meldung in der Statuszeile
func mtFinish(t *testing.T, lang Language, res copyResult) string {
	t.Helper()
	m := openCopyManager(t, newCopySource(), newMemFS("/srv/b"))
	m.language = lang
	m.fm.copy = fmCopyState{names: []string{"projekt"}, source: 0}
	updated, _ := m.fmFinishCopy(res)
	return updated.(AppModel).fm.message
}

// TestFinishCopyShowsAttrHint - Verweigerte das Ziel Zeit/Rechte bei 3
// Einträgen, endet die Meldung mit dem übersetzten Hinweis samt Zahl: nach
// Erfolg, nach Abbruch und neben einem Fehler. Ohne verweigerte Einträge
// bleibt die Meldung unverändert (kein Hinweis). Der Text hat in allen 41
// Sprachen genau einen Platzhalter %d (sonst „%!d(MISSING)“ in der Meldung).
func TestFinishCopyShowsAttrHint(t *testing.T) {
	if len(AvailableLanguages) != 41 {
		t.Fatalf("%d Sprachen, erwartet 41", len(AvailableLanguages))
	}
	type variant struct {
		name string
		res  copyResult
		base func(lang Language) string
	}
	fail := copyFailure{path: "/srv/b/x.txt", err: errors.New("boom")}
	variants := []variant{
		{"fertig", copyResult{files: 5, bytes: 27, attrFailures: 3}, func(l Language) string {
			return fmt.Sprintf(extraText(l, txtFMCopyDone), 5, formatSizeWithUnit(27))
		}},
		{"abgebrochen", copyResult{cancelled: true, attrFailures: 3}, func(l Language) string {
			return extraText(l, txtFMCopyCancelled)
		}},
		{"Fehler", copyResult{failures: []copyFailure{fail}, attrFailures: 3}, nil},
	}
	for _, opt := range AvailableLanguages {
		text := extraText(opt.Code, txtFMCopyAttrFailed)
		if strings.Count(text, "%d") != 1 || strings.Join(formatVerbs(text), " ") != "%d" {
			t.Errorf("%s: Text %q braucht genau einen Platzhalter %%d", opt.Code, text)
			continue
		}
		hint := " · " + fmt.Sprintf(text, 3)
		if strings.Contains(hint, "%!") {
			t.Errorf("%s: Hinweis %q fehlerhaft formatiert", opt.Code, hint)
		}
		for _, v := range variants {
			msg := mtFinish(t, opt.Code, v.res)
			if !strings.HasSuffix(msg, hint) {
				t.Errorf("%s/%s: Meldung %q endet nicht mit %q", opt.Code, v.name, msg, hint)
			}
			if v.base != nil && msg != v.base(opt.Code)+hint {
				t.Errorf("%s/%s: Meldung %q, erwartet %q", opt.Code, v.name, msg, v.base(opt.Code)+hint)
			}
		}
		// Ohne verweigerte Einträge: die bisherige Meldung, kein Hinweis
		plain := copyResult{files: 5, bytes: 27}
		if msg, want := mtFinish(t, opt.Code, plain), fmt.Sprintf(extraText(opt.Code, txtFMCopyDone), 5, formatSizeWithUnit(27)); msg != want {
			t.Errorf("%s: Meldung ohne Fehlschläge %q, erwartet %q", opt.Code, msg, want)
		}
	}
	// Die beiden Hauptsprachen sagen es in Worten
	if msg := mtFinish(t, LangDeutsch, copyResult{files: 1, attrFailures: 3}); !strings.Contains(msg, "3 Einträgen nicht übernommen") {
		t.Errorf("Deutsch: %q", msg)
	}
	if msg := mtFinish(t, LangEnglish, copyResult{files: 1, attrFailures: 3}); !strings.Contains(msg, "not kept for 3 entries") {
		t.Errorf("Englisch: %q", msg)
	}
}

// mtProgressModel baut ein Modell mitten im Kopieren: Stand mit Nummer seq,
// Kanal für weitere Meldungen.
//
// @param t - Test
// @param seq - Nummer des angezeigten Stands
// @return AppModel - Modell mit Fortschrittsdialog
// @return chan copyEvent - Ereigniskanal des Vorgangs
func mtProgressModel(t *testing.T, seq uint64) (AppModel, chan copyEvent) {
	t.Helper()
	m := openCopyManager(t, newCopySource(), newMemFS("/srv/b"))
	events := make(chan copyEvent, 8)
	m.fm.copy = fmCopyState{
		names: []string{"projekt"}, source: 0, events: events,
		copyProgress: copyProgress{seq: seq, doneFiles: 7, totalFiles: 20, doneBytes: 700, totalBytes: 2000},
	}
	m.fm.dialog = fmDialogCopying
	return m, events
}

// TestStaleProgressAfterConflictIgnored - Während einer Rückfrage holt die
// Oberfläche den Stand aus copyProgressBox (Nummer 10); im Ereigniskanal
// warten noch ältere Meldungen. Eine mit Nummer 5 wird verworfen (der Balken
// bleibt bei 7 Dateien und springt nicht zurück), die Oberfläche wartet aber
// weiter auf den Kanal (sonst bliebe der Vorgang hängen). Eine mit Nummer 11
// wird übernommen.
func TestStaleProgressAfterConflictIgnored(t *testing.T) {
	m, events := mtProgressModel(t, 10)
	msg := func(p copyProgress) fmCopyEventMsg {
		return fmCopyEventMsg{session: m.fm.session, event: copyEvent{progress: &p}}
	}

	updated, cmd := m.Update(msg(copyProgress{seq: 5, doneFiles: 2, totalFiles: 20, doneBytes: 200, totalBytes: 2000}))
	m = updated.(AppModel)
	if got := m.fm.copy.copyProgress; got.seq != 10 || got.doneFiles != 7 || got.doneBytes != 700 {
		t.Errorf("veraltete Meldung übernommen: seq %d, %d Dateien, %d Bytes", got.seq, got.doneFiles, got.doneBytes)
	}
	if cmd == nil {
		t.Fatal("kein Kommando: die Oberfläche wartet nicht weiter am Kanal")
	}
	// Das Kommando wartet wirklich am Ereigniskanal: eine neue Meldung kommt durch
	events <- copyEvent{progress: &copyProgress{seq: 11, doneFiles: 9, totalFiles: 20, doneBytes: 900, totalBytes: 2000}}
	next, ok := cfExec(t, cmd).(fmCopyEventMsg)
	if !ok || next.event.progress == nil || next.event.progress.seq != 11 {
		t.Fatalf("Kommando lieferte %+v statt der Meldung 11", next)
	}
	updated, cmd = m.Update(next)
	m = updated.(AppModel)
	if got := m.fm.copy.copyProgress; got.seq != 11 || got.doneFiles != 9 || got.doneBytes != 900 {
		t.Errorf("neuere Meldung nicht übernommen: seq %d, %d Dateien", got.seq, got.doneFiles)
	}
	if cmd == nil {
		t.Error("nach der neueren Meldung wartet niemand mehr am Kanal")
	}
}
