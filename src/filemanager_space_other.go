// Paket main - Datei-Manager: freier Platz auf dem lokalen PC (andere
// Systeme, Build 93)
//
// ssh-easy läuft unter Linux und Windows; auf allen anderen Systemen
// (z. B. macOS beim go vet) gibt es für den lokalen PC keine Anzeige.
//
// @author Kurt Ingwer
// @date   2026-12-01 20:20

//go:build !linux && !windows

package main

// localFreeSpace - auf diesem System keine Anzeige.
//
// @param native - lokaler Pfad (unbenutzt)
// @return fmSpace - leer
// @return bool - immer false
// @date   2026-12-01 20:20
func localFreeSpace(native string) (fmSpace, bool) {
	return fmSpace{}, false
}
