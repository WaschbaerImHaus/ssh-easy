// Paket main - Datei-Manager: freier Platz auf dem lokalen PC unter Linux
// (Build 93)
//
// @author Kurt Ingwer
// @date   2026-12-01 20:20

//go:build linux

package main

import "golang.org/x/sys/unix"

// localFreeSpace fragt den freien Platz per statfs ab (folgt wie df einem
// Symlink im Pfad; es werden nur Zahlen gelesen, nichts geöffnet).
//
// @param native - lokaler Pfad
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige
// @date   2026-12-01 20:20
func localFreeSpace(native string) (fmSpace, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(native, &st); err != nil {
		return fmSpace{}, false
	}
	// Negative Blockgrößen (unmöglich, aber nicht ausgeschlossen) werden
	// als riesige Zahl zu einem Überlauf - dann keine Anzeige
	return computeFreeSpace(st.Bavail, st.Blocks, uint64(st.Frsize), uint64(st.Bsize))
}
