// Paket main - Datei-Manager (MC-Modus): Fortschrittsmeldungen beim
// Kopieren und Verschieben (F5/F6)
//
// Bis Build 91 setzte der Ablauf (dispatch) den angezeigten Namen, sobald er
// eine Datei an die Arbeiter WEITERGAB. Mit 32 Arbeitern eilt dispatch der
// Übertragung voraus: Bei wenigen großen Dateien sind alle sofort vergeben,
// und der Dialog zeigte die ganze Zeit die letzte Datei der Liste, obwohl
// noch die erste lief. Nach dem letzten Auftrag blieb der Name stehen.
//
// Jetzt meldet jeder, der wirklich arbeitet, Beginn und Ende an:
//   - Arbeiter: Datei übertragen (copyData) und ggf. Quelle löschen,
//   - Verzeichnis-Aufträge: Mkdir + chmod,
//   - dispatch: Symlink anlegen.
//
// Angezeigt wird der zuletzt begonnene, noch laufende Eintrag. Läuft
// nichts, ist der Name leer.
//
// Gemeldet wird höchstens alle copyProgressInterval (100 ms). Wird eine
// Meldung wegen der Zeitsperre zurückgehalten, holt ein Zeitgeber sie am
// Ende des Intervalls nach (trailing edge) - so bleibt nie ein veralteter
// Stand stehen. Vor dem Ergebnis schließt closeProgress die Meldungen mit
// dem Endstand ab.
//
// @author Kurt Ingwer
// @date   2026-12-01 16:05
package main

import (
	"time"
)

// beginActive meldet einen Eintrag als "wird gerade bearbeitet" an. Darf
// gleichzeitig aufgerufen werden (Arbeiter, Verzeichnis-Aufträge).
//
// @param srcPath - Quellpfad (nur für die Anzeige, wird dort bereinigt)
// @return uint64 - Nummer für endActive
// @date   2026-11-30 12:47
func (r *copyRun) beginActive(srcPath string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		r.active = map[uint64]string{}
	}
	r.activeSeq++
	r.active[r.activeSeq] = srcPath
	return r.activeSeq
}

// endActive meldet einen Eintrag wieder ab und meldet das immer
// (gedrosselt, Zeitgeber holt nach), damit kein veralteter Name stehen
// bleibt. Bis Build 92 (erste Fassung) nur, wenn danach nichts mehr lief:
// Der Arbeiter meldet seinen Zählerstand (transfer) VOR endActive; war die
// fertige Datei die zuletzt begonnene, zeigte der Dialog ihren Namen bis
// zum nächsten Ereignis weiter.
//
// @param id - Nummer aus beginActive
// @date   2026-12-01 16:05
func (r *copyRun) endActive(id uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, id)
	r.sendProgressLocked(false)
}

// setScanning setzt die Anzeige "erfasse ..." unter r.mu (gleichzeitig
// kann ein Zeitgeber aus countScanned den Stand lesen).
//
// @param scanning - true = Erfassen läuft
// @date   2026-12-01 16:05
func (r *copyRun) setScanning(scanning bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.scanning = scanning
}

// activePathLocked liefert den zuletzt begonnenen, noch laufenden Eintrag
// (höchste Nummer). Bei 32 parallelen Arbeitern ist das eine Datei, die
// wirklich gerade übertragen wird; bei vielen kleinen Dateien wechselt der
// Name so mit jeder Meldung sichtbar. r.mu ist gesperrt.
//
// @return string - Quellpfad oder "" (nichts läuft)
// @date   2026-11-30 12:47
func (r *copyRun) activePathLocked() string {
	var best uint64
	current := ""
	for id, p := range r.active {
		if id > best {
			best, current = id, p
		}
	}
	return current
}

// sendProgress meldet den Fortschritt höchstens alle copyProgressInterval
// (force: sofort). Ist der Kanal voll, wird die Meldung verworfen - die
// nächste bringt ohnehin den neueren Stand.
//
// @param force - ohne Zeitsperre melden
// @date   2026-10-21 21:03
func (r *copyRun) sendProgress(force bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sendProgressLocked(force)
}

// sendProgressLocked wie sendProgress, r.mu ist bereits gesperrt. Sendet
// nie blockierend (voller Kanal = Meldung verwerfen), hält die Sperre also
// nicht lange. Hält die Zeitsperre eine Meldung zurück, holt ein Zeitgeber
// sie am Ende des Intervalls nach (höchstens einer ist gestellt). Nach
// closeProgress wird nichts mehr gemeldet.
//
// @param force - ohne Zeitsperre melden
// @date   2026-11-30 12:47
func (r *copyRun) sendProgressLocked(force bool) {
	if r.progressClosed {
		return
	}
	if since := time.Since(r.lastSent); !force && since < copyProgressInterval {
		if !r.progressPending {
			// Nachholen am Ende des Intervalls
			r.progressPending = true
			gen := r.progressGen
			r.progressTimer = time.AfterFunc(copyProgressInterval-since, func() { r.flushProgress(gen) })
		}
		return
	}
	r.emitProgressLocked()
}

// emitProgressLocked sendet den aktuellen Stand samt laufendem Eintrag
// (nicht blockierend) und macht einen gestellten Zeitgeber ungültig.
// r.mu ist gesperrt.
//
// @date   2026-11-30 12:47
func (r *copyRun) emitProgressLocked() {
	r.lastSent = time.Now()
	r.stopProgressTimerLocked()
	snapshot := r.progress
	snapshot.current = r.activePathLocked()
	select {
	case r.events <- copyEvent{progress: &snapshot}:
	default:
	}
}

// stopProgressTimerLocked hält einen gestellten Zeitgeber an und macht ihn
// ungültig (falls er schon läuft, erkennt flushProgress das an progressGen).
// So überlebt kein Zeitgeber den Vorgang. r.mu ist gesperrt.
//
// @date   2026-11-30 12:47
func (r *copyRun) stopProgressTimerLocked() {
	if r.progressTimer != nil {
		r.progressTimer.Stop()
		r.progressTimer = nil
	}
	r.progressPending = false
	r.progressGen++
}

// flushProgress ist der Zeitgeber für eine zurückgehaltene Meldung. Wurde
// inzwischen ohnehin gemeldet (andere Generation) oder ist der Vorgang
// fertig, passiert nichts.
//
// @param gen - Generation beim Stellen des Zeitgebers
// @date   2026-11-30 12:47
func (r *copyRun) flushProgress(gen uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progressClosed || !r.progressPending || gen != r.progressGen {
		return
	}
	r.progressTimer = nil
	r.emitProgressLocked()
}

// closeProgress meldet den Endstand (ohne laufenden Eintrag) und beendet die
// Fortschrittsmeldungen; danach kommt nur noch das Ergebnis. Ein gestellter
// Zeitgeber wird angehalten (emitProgressLocked) und meldet nichts mehr.
//
// @date   2026-11-30 12:47
func (r *copyRun) closeProgress() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progressClosed {
		return
	}
	r.emitProgressLocked()
	r.progressClosed = true
}
