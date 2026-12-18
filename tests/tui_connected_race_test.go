// Paket main - Tests: Oberfläche liest den Verbindungszustand nur gesperrt
// (Build 97)
//
// Hintergrund: Keepalive und Reconnect schreiben ConnectionStatus.Connected aus
// einer eigenen Goroutine (unter SSHManager.mu). Die Oberfläche (Liste, Status-
// seite, Taste t) las das Feld bis Build 96 direkt und damit ohne Sperre, ein
// Datenwettlauf. Seit Build 97 liest sie über SSHManager.IsConnected.
//
// Der Wettlauftest ist nur mit -race aussagekräftig. Die Verhaltenstests
// prüfen, dass sich die Anzeige beim Wechsel verbunden -> getrennt -> Eintrag
// entfernt richtig ändert (Statusseite, roter Tunnel, grüner Punkt, Taste t).
//
// @author Kurt Ingwer
// @date   2026-12-18 15:40
package main

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// tuiRaceModel baut ein Modell mit den Verbindungen "Other" und "Server"; der
// "Server" hat einen aktiven Tunnel (Port 1001, mit Tunnelfehler) und ist als
// verbunden eingetragen und aktiv. HOME zeigt auf einen Temp-Ordner, damit
// weder Log noch Konfiguration des Nutzers berührt werden.
//
// @param t - Test
// @return AppModel - Modell
// @return Connection - die verbundene Verbindung "Server"
// @date   2026-12-18 15:40
func tuiRaceModel(t *testing.T) (AppModel, Connection) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	m := newListTestModel(t, "Other", "Server")
	for i := range m.connections {
		if m.connections[i].Name == "Server" {
			m.connections[i].Tunnels = []TunnelConfig{{LocalPort: 1001, RemotePort: 1001, Enabled: true}}
		}
	}
	server := connByName(t, m, "Server")
	markConnected(m, server, map[int]string{1001: "belegt"})
	m.activeID = server.ID
	return m, server
}

// tuiStatusText rendert die Statusseite als Text.
func tuiStatusText(m AppModel) string {
	var s strings.Builder
	m.renderStatus(&s)
	return s.String()
}

// tuiLineWith liefert die erste Zeile, deren sichtbarer Text (ohne
// Farbcodes) das Stichwort enthält; leer, wenn es keine gibt.
func tuiLineWith(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(stripANSI(line), needle) {
			return line
		}
	}
	return ""
}

// tuiPressT sendet die Taste t an die Statusseite und liefert Kommando und
// Fehlermeldung (das Modell ist ein Wert: das Original bleibt unverändert).
func tuiPressT(m AppModel) (hasCmd bool, errorMsg string) {
	m.state = ViewStatus
	result, cmd := m.handleStatusKeys(keyMsgFor("t"))
	return cmd != nil, result.(AppModel).errorMsg
}

// TestUIConnectedReadIsRaceFree prüft Fall 1: Liste mit Tunnel, Statusseite und
// Taste t laufen in einer Schleife, während eine Goroutine Connected unter der
// Sperre des Managers umschaltet (wie keepaliveFailed). Mit -race muss das
// sauber bleiben; liest eine der drei Stellen status.Connected direkt, meldet
// der Race-Detektor einen Wettlauf.
func TestUIConnectedReadIsRaceFree(t *testing.T) {
	m, server := tuiRaceModel(t)

	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			m.sshManager.mu.Lock()
			status := m.sshManager.connections[server.ID].Status
			status.Connected = !status.Connected
			m.sshManager.mu.Unlock()
		}
	}()
	for i := 0; i < 300; i++ {
		renderListText(m)
		tuiStatusText(m)
		tuiPressT(m)
	}
	close(stop)
	writer.Wait()
}

// TestUIConnectedShowsStatusRedTunnelAndDot prüft Fall 2: Eine verbundene
// Verbindung zeigt auf der Statusseite "verbunden", in der Liste ihren
// fehlgeschlagenen Tunnel rot (Farbe 196) und den grünen Punkt, und zwar nur
// bei dieser Zeile.
func TestUIConnectedShowsStatusRedTunnelAndDot(t *testing.T) {
	withColorProfile(t)
	m, _ := tuiRaceModel(t)

	status := tuiStatusText(m)
	if !strings.Contains(status, m.lang.StatusConn) {
		t.Fatalf("Statusseite zeigt nicht %q:\n%s", m.lang.StatusConn, stripANSI(status))
	}
	if line := tuiLineWith(status, "localhost:1001"); !strings.Contains(line, "38;5;196") {
		t.Fatalf("fehlgeschlagene Tunnelzeile der Statusseite nicht rot:\n%q", line)
	}
	list := renderListText(m)
	if !strings.Contains(list, "38;5;196") {
		t.Fatalf("fehlgeschlagener Tunnel nicht rot:\n%q", list)
	}
	if n := strings.Count(stripANSI(list), "●"); n != 1 {
		t.Fatalf("%d grüne Punkte, erwartet genau 1 (nur die verbundene Zeile):\n%s", n, stripANSI(list))
	}
}

// TestUIAfterKeepaliveFailureShowsDisconnected prüft Fall 3: Nach einem
// Keepalive-Fehler (Connected=false unter der Sperre) zeigt die Statusseite
// "getrennt", der Tunnel ist nicht mehr rot (ein toter Tunnel zeigt keine
// Portfehler), der grüne Punkt fehlt, und Taste t öffnet kein Terminal,
// sondern meldet "keine aktive Verbindung".
func TestUIAfterKeepaliveFailureShowsDisconnected(t *testing.T) {
	withColorProfile(t)
	m, server := tuiRaceModel(t)

	m.sshManager.mu.Lock()
	m.sshManager.connections[server.ID].Status.Connected = false
	m.sshManager.mu.Unlock()

	status := tuiStatusText(m)
	if !strings.Contains(status, m.lang.StatusDisconn) || strings.Contains(stripANSI(status), m.lang.StatusConn) {
		t.Fatalf("Statusseite zeigt nicht %q:\n%s", m.lang.StatusDisconn, stripANSI(status))
	}
	list := renderListText(m)
	if strings.Contains(list, "38;5;196") {
		t.Fatalf("Tunnel trotz Trennung noch rot:\n%q", list)
	}
	if strings.Contains(stripANSI(list), "●") {
		t.Fatalf("grüner Punkt trotz Trennung:\n%s", stripANSI(list))
	}
	hasCmd, errorMsg := tuiPressT(m)
	if hasCmd || errorMsg != m.lang.NoActiveConn {
		t.Fatalf("Taste t: Kommando=%v, Meldung %q; erwartet kein Kommando und %q", hasCmd, errorMsg, m.lang.NoActiveConn)
	}
}

// TestUIAfterKeepaliveFailedCallShowsDisconnected prüft Fall 3 mit dem echten
// Weg: keepaliveFailed (nicht von Hand gesetzt) markiert die Verbindung als
// getrennt; die Oberfläche folgt. Der anschließende Reconnect-Lauf wird mit
// Shutdown beendet, bevor er wählt.
func TestUIAfterKeepaliveFailedCallShowsDisconnected(t *testing.T) {
	m, server := tuiRaceModel(t)
	defer m.sshManager.Shutdown()

	m.sshManager.keepaliveFailed(server.ID, errors.New("keine Antwort"))

	if !strings.Contains(tuiStatusText(m), m.lang.StatusDisconn) {
		t.Fatal("Statusseite zeigt nach keepaliveFailed nicht \"getrennt\"")
	}
	if hasCmd, errorMsg := tuiPressT(m); hasCmd || errorMsg != m.lang.NoActiveConn {
		t.Fatalf("Taste t: Kommando=%v, Meldung %q", hasCmd, errorMsg)
	}
}

// TestUIAfterDisconnectEntryRemovedNoCrash prüft Fall 4: Wird der Eintrag
// entfernt (Disconnect), zeigt die Statusseite "getrennt", Taste t meldet
// "keine aktive Verbindung", und es gibt keinen Absturz (kein nil-Zugriff auf
// den fehlenden Status), weder in der Liste noch in der Statusseite.
func TestUIAfterDisconnectEntryRemovedNoCrash(t *testing.T) {
	withColorProfile(t)
	m, server := tuiRaceModel(t)

	m.sshManager.Disconnect(server.ID)

	status := tuiStatusText(m)
	if !strings.Contains(status, m.lang.StatusDisconn) {
		t.Fatalf("Statusseite zeigt nicht %q:\n%s", m.lang.StatusDisconn, stripANSI(status))
	}
	list := renderListText(m)
	if strings.Contains(list, "38;5;196") || strings.Contains(stripANSI(list), "●") {
		t.Fatalf("Liste zeigt nach Disconnect noch Verbindungszustand:\n%s", stripANSI(list))
	}
	hasCmd, errorMsg := tuiPressT(m)
	if hasCmd || errorMsg != m.lang.NoActiveConn {
		t.Fatalf("Taste t: Kommando=%v, Meldung %q; erwartet kein Kommando und %q", hasCmd, errorMsg, m.lang.NoActiveConn)
	}
	// Ein zweites Trennen derselben ID ist harmlos
	m.sshManager.Disconnect(server.ID)
}

// tuiSetClient trägt einen Platzhalter-SSH-Client in den Status der
// Verbindung ein (ein leerer ssh.Client genügt: Die Taste t baut daraus nur
// das Kommando, führt es aber nicht aus).
//
// @param m - Modell
// @param id - Verbindungs-ID
// @date   2026-12-18 16:20
func tuiSetClient(m AppModel, id string) {
	m.sshManager.mu.Lock()
	m.sshManager.connections[id].Status.SSHClient = &ssh.Client{}
	m.sshManager.mu.Unlock()
}

// TestUIKeyTConnectedWithClientStartsTerminal prüft: Bei bestehender
// Verbindung mit Client liefert Taste t ein Kommando (Terminal öffnen) und
// keine Fehlermeldung.
func TestUIKeyTConnectedWithClientStartsTerminal(t *testing.T) {
	m, server := tuiRaceModel(t)
	tuiSetClient(m, server.ID)
	hasCmd, errorMsg := tuiPressT(m)
	if !hasCmd || errorMsg != "" {
		t.Fatalf("Taste t bei bestehender Verbindung: Kommando=%v, Meldung %q", hasCmd, errorMsg)
	}
}

// TestUIKeyTDisconnectedWithClientStillRegisteredRefuses prüft den Kern des
// Wettlaufs: Der Eintrag und der alte Client sind noch da, Connected ist aber
// (unter der Sperre) false, weil der Keepalive die Leitung für tot erklärt hat.
// Taste t darf KEIN Terminal auf den toten Client öffnen und meldet "keine
// aktive Verbindung".
func TestUIKeyTDisconnectedWithClientStillRegisteredRefuses(t *testing.T) {
	m, server := tuiRaceModel(t)
	tuiSetClient(m, server.ID)
	m.sshManager.mu.Lock()
	m.sshManager.connections[server.ID].Status.Connected = false
	m.sshManager.mu.Unlock()
	hasCmd, errorMsg := tuiPressT(m)
	if hasCmd || errorMsg != m.lang.NoActiveConn {
		t.Fatalf("Taste t bei toter Leitung: Kommando=%v, Meldung %q; erwartet kein Kommando und %q", hasCmd, errorMsg, m.lang.NoActiveConn)
	}
}

// TestUIKeyTUnknownIDRefuses prüft den Randfall: Ist die aktive ID dem Manager
// unbekannt (Eintrag längst getrennt, Statusseite noch offen), meldet Taste t
// "keine aktive Verbindung" statt abzustürzen.
func TestUIKeyTUnknownIDRefuses(t *testing.T) {
	m, _ := tuiRaceModel(t)
	m.activeID = "gibt-es-nicht"
	hasCmd, errorMsg := tuiPressT(m)
	if hasCmd || errorMsg != m.lang.NoActiveConn {
		t.Fatalf("Taste t mit unbekannter ID: Kommando=%v, Meldung %q", hasCmd, errorMsg)
	}
}

// TestUIStatusDuringReconnectKeepsFailedTunnelRed prüft die Statusseite
// WÄHREND eines Reconnects: Der Eintrag ist noch da, die Verbindung aber
// getrennt, und der Tunnelfehler ist noch gesetzt. Die Seite zeigt "getrennt",
// die fehlgeschlagene Tunnelzeile bleibt rot (der Nutzer soll den Fehler auch
// während des Wiederverbindens sehen). Die Liste dagegen färbt nichts rot und
// zeigt keinen Punkt.
func TestUIStatusDuringReconnectKeepsFailedTunnelRed(t *testing.T) {
	withColorProfile(t)
	m, server := tuiRaceModel(t)
	m.sshManager.mu.Lock()
	managed := m.sshManager.connections[server.ID]
	managed.Status.Connected = false
	managed.reconnecting = true
	m.sshManager.mu.Unlock()

	status := tuiStatusText(m)
	if !strings.Contains(status, m.lang.StatusDisconn) {
		t.Fatalf("Statusseite zeigt nicht %q:\n%s", m.lang.StatusDisconn, stripANSI(status))
	}
	if line := tuiLineWith(status, "localhost:1001"); !strings.Contains(line, "38;5;196") {
		t.Fatalf("fehlgeschlagene Tunnelzeile während des Reconnects nicht rot:\n%q", line)
	}
	list := renderListText(m)
	if strings.Contains(list, "38;5;196") || strings.Contains(stripANSI(list), "●") {
		t.Fatalf("Liste zeigt während des Reconnects Verbindungszustand:\n%s", stripANSI(list))
	}
}
