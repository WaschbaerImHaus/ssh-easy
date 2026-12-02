// Paket main - Tests: freier Platz, Vergleich mit statfs (nur Linux, Build 93)
//
// Der Vergleich mit unix.Statfs gibt es nur unter Linux (unter Windows fehlt
// unix.Statfs_t, unter macOS heißen die Felder anders). Die plattformneutralen
// Tests des freien Platzes stehen in filemanager_space_test.go.
//
// @author Kurt Ingwer
// @date   2026-12-02 19:40

//go:build linux

package main

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestLocalFSFreeSpace - der lokale PC liefert unter Linux die Werte von
// statfs (hier verglichen mit einem eigenen Aufruf; die Zahl der freien
// Blöcke kann sich zwischen beiden Aufrufen leicht ändern).
func TestLocalFSFreeSpace(t *testing.T) {
	local, dir := newLocalTestFS(t)
	got, ok := local.FreeSpace(dir)
	if !ok {
		t.Fatal("keine Anzeige für das Temp-Verzeichnis")
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	want := st.Blocks * uint64(st.Frsize)
	if got.total != want || got.percent < 0 || got.percent > 100 || got.free > got.total {
		t.Errorf("FreeSpace = %+v, gesamt laut statfs %d", got, want)
	}
	if _, ok := local.FreeSpace(dir + "/gibt-es-nicht/x"); ok {
		t.Error("Anzeige für einen nicht vorhandenen Pfad")
	}
}

// TestSFTPFreeSpaceRealServer - gegen den In-Prozess-SFTP-Server (die
// Erweiterung statvfs@openssh.com ist echt): die Werte stimmen mit statfs
// auf demselben Verzeichnis überein; ein Fehler (Pfad fehlt) schaltet die
// Anzeige für diese Verbindung ab, und danach geht keine Anfrage mehr hinaus
// (auch nicht für gültige Pfade).
func TestSFTPFreeSpaceRealServer(t *testing.T) {
	srv := startSFTPTestServer(t)
	fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
	got, ok := fsys.FreeSpace(srv.root)
	if !ok {
		t.Fatal("keine Anzeige trotz Erweiterung")
	}
	var st unix.Statfs_t
	if err := unix.Statfs(srv.root, &st); err != nil {
		t.Fatal(err)
	}
	if got.total != st.Blocks*uint64(st.Frsize) || got.percent < 0 || got.percent > 100 {
		t.Errorf("FreeSpace = %+v, statfs: %d Blöcke x %d", got, st.Blocks, st.Frsize)
	}
	if fsys.space.off.Load() {
		t.Error("Anzeige nach Erfolg abgeschaltet")
	}
	if _, ok := fsys.FreeSpace(srv.root + "/gibt-es-nicht"); ok {
		t.Error("Anzeige für nicht vorhandenen Pfad")
	}
	if !fsys.space.off.Load() {
		t.Error("Anfragefehler hat die Anzeige für die Verbindung nicht abgeschaltet")
	}
	if _, ok := fsys.FreeSpace(srv.root); ok {
		t.Error("nach dem Abschalten kam noch eine Anzeige")
	}
}
