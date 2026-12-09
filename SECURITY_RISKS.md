# Sicherheitsrisiken - ssh-easy

## Offen

### Direktweg Server 1 → Server 2: Freigabe des Schlüssels während der Übertragung (akzeptiertes Risiko)

**Dateien:** `src/filemanager_direct.go`, `src/filemanager_direct_run.go`, `src/filemanager_direct_exec.go`, `src/filemanager_copy.go` (`finishDirectLevel`), `src/ssh_agent_restricted*.go`, `src/tui_filemanager_direct.go`
**Schweregrad:** MITTEL (nur nach ausdrücklicher Bestätigung j/y bei jedem Start)

Für die Direktübertragung (Build 94) baut Server 1 selbst die Verbindung zu Server 2 auf und
meldet sich über den eingeschränkten Agenten von ssh-easy an. Ab „j“/„y“ im Risikohinweis bis
zum Ende der Anmeldung von rsync (Freigabe wird nach der ersten Ausgabe geschlossen) gilt:
Root oder ein Programm des eigenen Kontos auf Server 1 kann den weitergereichten Agent-Socket
nutzen. Der Agent signiert nur nach session-bind an genau den Host-Key von Server 2, nur
Anmeldeanfragen für den Benutzer von Server 2 und höchstens zwei Unterschriften je Freigabe
(Probeverbindung und rsync haben je eine eigene, kurzlebige Freigabe). Wer damit früher als
rsync zum Zug kommt, ist aber als dieser Benutzer bei Server 2 angemeldet und kann sich dort
dauerhaften Zugang einrichten (z. B. eigenen Schlüssel in `authorized_keys`). Das lässt sich
technisch nicht verhindern, solange Server 1 sich selbst anmelden soll.

**Maßnahme:** Nutzerentscheidung (Plan Build 94, „ok, mach so“): Risikohinweis vor JEDEM
Start, nur j/y startet direkt, „n“ geht über diesen PC, q/Esc bricht ab, Enter bewirkt nichts.
Seit dem Sicherheitsfix vom 2026-12-08 bekommt Server 1 VOR dieser Bestätigung keine Freigabe
mehr (vorher lief die Probeverbindung schon in der Vorprüfung), und der Hinweis nennt das
Risiko des dauerhaften Zugangs ausdrücklich, mit Quelle, Benutzer und Ziel. Gleiches Konto
(Kopie auf dem Server selbst) braucht keinen Agenten und keinen Hinweis.

**Restrisiko geteilte Fensterverbindung (NIEDRIG):** Kann ssh-easy keine eigene zweite
Verbindung zu Server 1 ohne Passwort aufbauen (Fenster per Passwort angemeldet), nutzt der
Direktweg die Verbindung des Quellfensters mit. sshd nimmt die Agent-Weiterleitung nur einmal
je Verbindung an; der Agent-Socket (`SSH_AUTH_SOCK`) bleibt auf Server 1 deshalb bis zum
Schließen des Fensters bzw. des Datei-Managers bestehen. Außerhalb einer aktiven Freigabe lehnt
der Router (`agentForwardRouter.handle`) jeden Agent-Kanal ab, der Socket liefert dann nichts;
das Risiko beschränkt sich also auf dieselben Zeitfenster wie oben. Ein vorhandener Socket
zeigt Programmen auf Server 1 aber, dass ssh-easy dort Agenten weiterreicht.

**Restrisiko Unicode-Normalisierung am Ziel (NIEDRIG):** Geschwister, die sich nur in
Groß-/Kleinschreibung oder Punkten/Leerzeichen am Ende unterscheiden (`looseTargetKey`), laufen
seit dem 2026-12-08 über lokal. Namen, die erst ein normalisierendes Dateisystem auf Server 2
gleichsetzt (NFC/NFD, z. B. ZFS mit `normalization=formD` oder ein CIFS-Einhängepunkt), erkennt
diese Regel nicht; die Gegenprobe vergleicht nur Typ und Größe. Beim Verschieben könnte dann
eine Quelle gelöscht werden, deren Inhalt am Ziel durch ihr Geschwister ersetzt wurde. Auf
üblichen Linux-Servern (ext4, xfs, btrfs) tritt das nicht auf.

**Restrisiko Austausch des obersten Verzeichnisses (NIEDRIG, seit 2026-12-08):** ssh-easy
legt jedes oberste Verzeichnis des Direktwegs vor rsync selbst exklusiv an (`claimDirectTops`)
und prüft es vor dem Nachsetzen von Zeit/Rechten, vor dem Löschen der Quelle (F6) und vor jeder
Ebene von `finishDirs` frisch per Lstat (echtes Verzeichnis, eigene UID, kein Schreibrecht für
Gruppe/Andere); die Gegenprobe verwirft Einträge mit fremdem Besitzer. SFTP kennt aber kein
`openat()`/`O_NOFOLLOW`: Wer im Zielverzeichnis schreiben darf (gruppenbeschreibbar ohne
Sticky-Bit), kann das Verzeichnis zwischen Prüfung und SFTP-setstat bzw. zwischen dem Anlegen
und dem Start von rsync umbenennen und ein eigenes hinlegen (z. B. in einer Schleife hin und
her). Dann kann (a) ein setstat einem untergeschobenen Symlink folgen und Rechte einer eigenen
Datei auf die der Quelle setzen, oder (b) rsync in das fremde Verzeichnis schreiben; die
Gegenprobe erkennt das danach (fremder Besitzer), der Eintrag läuft über lokal, bei F6 bleibt
die Quelle. Das Zeitfenster ist je oberstem Verzeichnis eine Rundreise bzw. eine Ebene von
`finishDirs`. Gleiches Restrisiko wie beim Weg über lokal („Austausch eines Verzeichnisses
während des Kopierens“). Eine vollständige Lösung für die Rechte wäre setstat über ein Handle
(SFTP open + fstat-Vergleich + fsetstat); dafür müsste `remoteFS` erweitert werden.
Nicht betroffen: root auf Server 2 (kann ohnehin alles). Server, deren SFTP-Konto ein anderes
ist als das von rsync (z. B. sftp-server per sudo), bekommen keinen Direktweg mehr für
Verzeichnisse: rsync kann in das von SFTP angelegte Verzeichnis nicht schreiben bzw. die
Gegenprobe sieht einen anderen Besitzer, alles läuft über lokal (fail-closed, kein
Datenverlust).

**Kein Restrisiko mehr – Musterzeichen im Zielpfad:** Ein Zielpfad mit `*`, `?`, `[` oder `\`
geht beim Weg Server 1 → Server 2 nie direkt (`validDirectRemoteTarget`), sondern über lokal.

### Datei-Manager: Austausch eines Verzeichnisses während des Kopierens (Restrisiko)

**Dateien:** `src/filemanager_copy.go`, `src/filemanager_dirbatch.go`
**Schweregrad:** NIEDRIG

Wer im Zielverzeichnis schreiben darf, könnte ein gerade angelegtes bzw. vorhandenes
Unterverzeichnis während des Kopierens umbenennen und durch einen Symlink ersetzen.
Folgende Dateien landen dann im Ziel des Links. SFTP bietet keine `openat()`/`O_NOFOLLOW`-
Operationen für Pfadbestandteile, daher nicht vollständig vermeidbar. Abschwächung: neue
Verzeichnisse sind während des Kopierens 0700, jede Datei wird exklusiv (`O_EXCL`) unter
Temp-Namen angelegt. Nur relevant bei Zielverzeichnissen, in die Dritte schreiben dürfen.
Das mkdir-Bündel (Build 92) arbeitet seit dem Audit vom 2026-11-30 mit festem
Arbeitsverzeichnis (`cd -P` in das neue Verzeichnis X, `pwd -P` = X, relative Pfade). Wer im
Elternverzeichnis von X schreiben darf, kann X aber vor dem `cd` durch ein eigenes echtes
Verzeichnis ersetzen; dann entstehen die leeren 0700-Verzeichnisse dort, und das folgende
Kopieren per SFTP landet ebenfalls dort (dasselbe Restrisiko wie oben).

### Datei-Manager: Austausch eines Verzeichnisses während des Löschens (Restrisiko)

**Dateien:** `src/filemanager_delete.go`, `src/filemanager_delete_bulk.go`, `src/filemanager_exec.go`
**Schweregrad:** NIEDRIG

Zwischen `Lstat` (Eintrag ist ein Verzeichnis) und `ReadDir`/`Remove` seines Inhalts könnte
jemand mit Schreibrecht im betroffenen Verzeichnis es durch einen Symlink auf ein fremdes
Verzeichnis ersetzen; dessen Inhalt würde dann mit den Rechten des Nutzers gelöscht.
`rm -rf` vermeidet das mit `openat()`/`unlinkat()`, SFTP kennt dafür keine Operationen.
Abschwächung: Symlinks selbst werden nie verfolgt, Namen mit `/`, `\` oder Steuerzeichen
werden abgelehnt; seit Build 68 wird nach jedem Einlesen die Kette und vor jedem Löschen das
Elternverzeichnis per Lstat geprüft und zusätzlich der kanonische Pfad (SFTP `realpath`)
verglichen (ganze Kette), ein Austausch bricht das Löschen dort ab. Seit Build 90 wird
vorab parallel gelesen; die ganze Kette wird deshalb zusätzlich beim Betreten jedes
Verzeichnisses (vor dem ersten Kind) erneut geprüft. Bei Servern, deren `realpath` Symlinks
nicht auflöst, bleibt für weiter oben liegende Verzeichnisse zwischen zwei Betreten nur die
Lstat-Prüfung des Elternverzeichnisses vor jedem `Remove`: Ein Austausch eines
Großelternverzeichnisses mitten in einem großen Verzeichnis kann so höchstens dessen
restliche Einträge treffen, deren Pfad durch den Link auf gleich aufgebaute Ziele führt.
Übrig bleibt sonst das kurze Fenster zwischen Prüfung und `Remove`. Nur
relevant beim Löschen in Verzeichnissen, in die Dritte schreiben dürfen.

**rm-Weg (Build 92, Linux-Server mit GNU rm):** Bis zum Audit vom 2026-11-30 bekam rm
absolute Pfade; ein Austausch des Fensterverzeichnisses gegen einen Symlink während rm noch
am ersten Eintrag arbeitete, lenkte die folgenden Einträge in das Linkziel (HOCH, behoben,
siehe SECURITY_FIXED.md). Seitdem wechselt der Befehl per `cd -P` in das kanonische
Fensterverzeichnis, belegt per `pwd -P` und Prüfdatei VOR dem ersten Löschen, dass es das von
SFTP geprüfte ist, und löscht nur relative Namen; unterhalb jedes Eintrags folgt GNU rm keinem
Symlink. Was bleibt:
- **Austausch gegen ein anderes echtes Verzeichnis (NIEDRIG, nicht nachgestellt; präzisiert
  nach dem Gegen-Audit vom 2026-12-01):** Wer im Elternverzeichnis schreiben darf, kann das
  Fensterverzeichnis zwischen SFTP-Prüfung und `cd` durch ein anderes echtes Verzeichnis
  ersetzen und die Prüfdatei hineinschieben. rm löscht dann die markierten Namen in
  JEDEM Verzeichnis, das die Angreiferin an den Pfad des Fensterverzeichnisses bringen kann
  UND in das sie die Prüfdatei schreiben kann – nicht nur in ihren eigenen Verzeichnissen.
  Theoretisches Beispiel: ein fremdes, für sie beschreibbares Sticky-Verzeichnis, das direkt
  in einem ihr gehörenden Ordner liegt; Umbenennen im selben Elternordner braucht kein
  Schreibrecht auf das Verzeichnis selbst. Getroffen werden dort nur gleichnamige Einträge
  (gleichnamige Symlinks entfernt rm nur als Link, unterhalb folgt GNU rm keinem Symlink).
  Keine Verschlechterung: Der bisherige SFTP-Weg prüft die Identität des Verzeichnisses
  ebenso wenig (nur Lstat-Zustand und RealPath, die ein solcher Austausch beide besteht).
- Die Lstats nach rm gehen über absolute Pfade. Ein Austausch während dieser Lstats, der vor
  der folgenden Prüfung des Fensterverzeichnisses rückgängig gemacht wird, kann die Meldung
  verfälschen (ein Eintrag gilt als gelöscht, obwohl rm ihn z. B. mangels Rechten stehen
  ließ). Dasselbe gilt, wenn der Nutzer genau während dieser Lstats Esc drückt: Dann
  entfällt die Prüfung des Fensterverzeichnisses, damit Esc keine weiteren Serveranfragen
  auslöst und die per rm gelöschten Namen ihre Markierung verlieren. Es wird dadurch
  nichts zusätzlich gelöscht.
- Server, deren `realpath` Symlinks nicht auflöst: Das Fensterverzeichnis ist dann womöglich
  nicht kanonisch, `pwd -P` weicht ab (Exit 92), rm ist für die Verbindung aus und es gilt
  der SFTP-Weg (nur langsamer).

### Datei-Manager: Esc beendet rm nicht hinter einem signalschluckenden Wrapper (Restrisiko)

**Dateien:** `src/filemanager_exec.go` (`probeBulkKill`, `bulkKillProbeCommand`)
**Schweregrad:** NIEDRIG

Beim Löschen per rm (Build 92) sendet Esc das Signal KILL an den Befehl. Damit rm danach
wirklich endet, gibt ssh-easy rm je Verbindung erst frei, wenn ein harmloser Prüfbefehl
(`sh -c 'exec sleep 30'`) auf genau diesem Weg mit Exit-Signal KILL endet (`ForceCommand`
bzw. `command=` lehnen Signale ab, OpenSSH vor 7.9 kennt sie nicht; dann bleibt rm aus).
Ein Wrapper auf dem Server (ForceCommand-Skript o. ä.), der Signale für echte Befehle
schluckt, den Prüfbefehl aber selbst mit KILL beendet oder ein Exit-Signal KILL vortäuscht,
besteht die Prüfung. Nach Esc liefe rm dann weiter und löschte die markierten Einträge
vollständig. Betroffen ist nur, was der Nutzer ohnehin zum Löschen bestätigt hat (j/y); es
wird nichts anderes gelöscht. Ein solcher Wrapper kann auch jeden anderen Befehl verfälschen
und ist nicht vertrauenswürdig.

**Maßnahme:** Akzeptiert (Nutzerentscheidung 2026-11-16 für den rm-Weg). Abschalten ginge
nur im Code (`bulkEnabled`).

### Datei-Manager: unbegrenzte Verzeichnisliste beim Anzeigen (Restrisiko)

**Dateien:** `src/filemanager_panel.go` (`readPanelDir`), `github.com/pkg/sftp` `ReadDir`
**Schweregrad:** NIEDRIG

Ein bösartiger Server kann beim Öffnen eines Verzeichnisses beliebig viele Einträge
liefern; `ReadDir` sammelt sie vollständig im Speicher. Beim Kopieren gilt eine Grenze
(1 000 000 Einträge / 128 Ebenen), beim Anzeigen nicht. Abhilfe wäre ein eigenes,
begrenztes Lesen über die SFTP-Pakete. Betrifft nur Verbindungen zu bösartigen Servern.

### Datei-Manager: find-Schnellweg glaubt einer Stichprobe (Restrisiko)

**Dateien:** `src/filemanager_fastscan.go`, `src/filemanager_fastscan_sample.go`
**Schweregrad:** NIEDRIG

Beim Erfassen per find (Build 90) prüft ssh-easy die markierten Verzeichnisse selbst und
eine Stichprobe darunter per SFTP (bis 16 Einträge per Lstat, davon 4 der tiefsten, und bis
8 Verzeichnisse mit höchstens 256 Einträgen per ReadDir). Bei kleinen Bäumen umfasst die
Stichprobe alles; bei großen Bäumen bleibt eine Abweichung außerhalb der Stichprobe
unentdeckt. Ein Server, dessen find-Sicht (Wrapper, chroot, anderer Rechner) bewusst nur
an wenigen Stellen abweicht, wird nicht sicher erkannt. Folgen:
- Von find verschwiegene Einträge werden still nicht kopiert. Beim Verschieben bleibt ihr
  Quellverzeichnis stehen (nicht leer), der oberste Eintrag gilt als unvollständig. Die
  Daten gehen nicht verloren.
- Von find erfundene oder falsch typisierte Einträge scheitern in der Kopierphase (Öffnen,
  ReadLink) oder beim Aufräumen: Seit Build 90 löscht das Aufräumen beim Verschieben nur per
  `RemoveDir` (rmdir), nie eine Datei.
- Ein von find als Datei ausgegebener Symlink würde wie eine Datei gelesen (SFTP folgt beim
  Öffnen dem Link); kopiert wird dann der Inhalt des Linkziels, verschoben (gelöscht) nur
  der Link selbst.
Die SFTP-Sicht ist die maßgebliche; ein Server, der auch per SFTP lügt, ist ohnehin
nicht vertrauenswürdig. Schnellweg abschalten ginge nur im Code (`fastScanEnabled`).

**Maßnahme:** Akzeptiert (Tempo bei großen Bäumen, Nutzerwunsch Build 90). Möglich wäre ein
vollständiger Abgleich der Zahl der Einträge je Verzeichnis nach dem Kopieren (OPTIMIZE.md).

### Datei-Manager: hängender find-Kanal trennt die Verbindung (akzeptiertes Risiko)

**Datei:** `src/filemanager_fastscan.go` (`runTreeList`), `src/filemanager_remote.go` (`AbortTreeList`)
**Schweregrad:** NIEDRIG (Verfügbarkeit)

Bestätigt ein Server das Schließen des find-Kanals nicht binnen 5 s, trennt ssh-easy die
ganze SSH-Verbindung des Fensters: golang.org/x/crypto/ssh gibt einen Kanal lokal erst mit
der Bestätigung der Gegenseite oder mit dem Ende der Verbindung frei. Das Kopieren meldet
dann „Verbindung unterbrochen“, das Fenster muss neu verbinden. Bei Esc geschieht das
Trennen im Hintergrund, nachdem der Vorgang schon beendet ist. Ein normaler Server
(OpenSSH) bestätigt sofort; betroffen sind nur hängende oder bösartige Server.

### Build: Codesign-Passwort im Speicher der Build-Shell (akzeptiertes Risiko)

**Datei:** `build.sh`
**Schweregrad:** NIEDRIG

Seit Build 90 sehen Kindprozesse `SSH_EASY_CODESIGN_PASSWORD` nicht mehr. Die Variable steht
aber weiter in der Umgebung des Prozesses, der build.sh startet (z. B. der aufrufenden
Shell oder `/proc/<pid>/environ` des bash-Prozesses von build.sh selbst, lesbar nur für den
Nutzer und root). Ohne `$XDG_RUNTIME_DIR` liegt die Passwortdatei (0600) kurz unter
`$TMPDIR`/tmp. `SSH_EASY_CODESIGN_PASSFILE` (Datei 0600) ist der bessere Weg.

### SHA1 in known_hosts-Verifikation (akzeptiertes Risiko)

**Datei:** `src/ssh.go` – Funktion `matchesHashedKnownHost()`
**Schweregrad:** NIEDRIG (False Positive des Scanners)

OpenSSH hasht bekannte Hostnamen mit HMAC-SHA1 im Format `|1|SALT|HASH` (RFC-Format).
Die Funktion liest dieses Format nur – sie erzeugt keine eigenen SHA1-Signaturen.
SHA1 hier durch SHA256 zu ersetzen würde alle gehashten known_hosts-Einträge
unlesbar machen (Inkompatibilität mit OpenSSH). Das ist ein Protokoll-Requirement,
keine freie Designentscheidung.

**Maßnahme:** Keine Änderung möglich ohne OpenSSH-Kompatibilität zu brechen.

---

### io.Copy ohne Größenlimit in Tunnel-Handler (akzeptiertes Risiko)

**Datei:** `src/ssh.go` – Funktion `handleTunnelConnection()`
**Schweregrad:** NIEDRIG (False Positive des Scanners)

Der bidirektionale TCP-Tunnel kopiert Daten ohne künstliches Datenlimit.
Für einen Port-Forwarding-Tunnel ist das korrekt – ein Datenbank-Dump oder
Dateitransfer über den Tunnel kann mehrere Gigabyte umfassen. Ein `io.LimitReader`
würde die primäre Nutzfunktion des Tools zerstören.

Der SSH-Protokoll-Stack (`golang.org/x/crypto/ssh`) implementiert eigenständig
Flow-Control (SSH-Window-Size). DoS über den Tunnel ist damit nur möglich, wenn
der Benutzer einen bösartigen SSH-Server verbunden hat – was außerhalb des
Bedrohungsmodells dieses Tools liegt.

**Maßnahme:** Keine Änderung sinnvoll.

### OSC 52: Remote-Server kann die lokale Zwischenablage beschreiben (akzeptiertes Risiko)

**Datei:** `src/osc52.go` – `osc52Writer`
**Schweregrad:** NIEDRIG

Seit Build 44 schreibt ssh-easy OSC-52-Sequenzen aus der SSH-Ausgabe in die
lokale Zwischenablage – das ist der Zweck der Funktion (Kopieren aus Claude Code,
vim, tmux). Ein bösartiger oder kompromittierter Server könnte damit unbemerkt
Text in die Zwischenablage legen (z.B. einen Befehl, den der Nutzer später
lokal einfügt). Gleiches Verhalten wie Windows Terminal, kitty, WezTerm u.a.

Gegenmaßnahmen:
- Steuerzeichen (außer Tab/CR/LF) werden entfernt – kein Paste-Jacking über
  `ESC[201~` (Build 45)
- Nur Schreiben – Leseanfragen (`?`) werden nie beantwortet, der Server kann
  die Zwischenablage nicht auslesen
- Größenlimit 1 MiB, übergroße Sequenzen werden verworfen
- Nur in einer interaktiven Session, die der Nutzer selbst geöffnet hat, zu
  einem per known_hosts verifizierten Host

**Maßnahme:** Akzeptiert. Optional später: Schalter in der Konfiguration zum
Deaktivieren von OSC 52.

---

### Auto-Update: Signaturschlüssel und Altversionen (akzeptiertes Risiko)

**Datei:** `src/updater.go`, `src/releasesig/`
**Schweregrad:** NIEDRIG (nur wenn vom Nutzer eingeschaltet, Standard: aus)

Seit Build 51 ist jedes Release mit Ed25519 signiert; ein gestohlener
GitHub-Token allein reicht nicht mehr für ein Schad-Update. Verbleibend:

- **Privater Schlüssel auf dem Build-Rechner** (`~/.config/ssh-easy/release-signing.key`,
  0600, nicht im Repo, nicht bei GitHub). Wer diesen LXC übernimmt, hat Schlüssel
  und Token zugleich. Geht der Schlüssel verloren, können installierte Versionen
  keine Updates mehr prüfen – sie müssen einmal von Hand aktualisiert werden.
  **Schlüssel sicher (offline) sichern.** Eine Rotation ohne Neuinstallation
  ist noch nicht vorgesehen (OPTIMIZE.md).
- **Builds bis einschließlich 50** kennen die Signatur noch nicht und prüfen nur
  die SHA-256 der GitHub-API. Für sie gilt das alte Risiko (Konto/Token →
  manipuliertes Update), bis sie einmal auf Build 51+ aktualisiert sind.
- Das GitHub-Token liegt weiterhin im Klartext in lokalen Notizen
  (`.claude/CLAUDE.md`, nicht im Repo). Token mit minimalen Rechten und kurzer
  Laufzeit verwenden.
- Unter Windows zeigt die Benutzerkontensteuerung beim Setup „Unbekannter
  Herausgeber“ (keine Authenticode-Signatur).

Restrisiko Windows-Setup: Der Setup-Ordner gehört dem Benutzer. Schadsoftware
mit Benutzerrechten könnte im Bruchteil einer Sekunde zwischen Ordnerprüfung
und Start eine DLL ablegen; NSIS 3 lädt System-DLLs jedoch nur aus System32.

**Maßnahme:** Signatur umgesetzt (Build 51). Optional später: Schlüsselrotation
und Authenticode (OPTIMIZE.md).

### DNS-Fallback über öffentliche Server (akzeptiertes Risiko)

**Datei:** `src/net_dial.go`
**Schweregrad:** NIEDRIG

Antwortet der DNS-Server des Netzwerks nicht (Timeout/Serverfehler), gehen
Hostnamen-Anfragen unverschlüsselt an 1.1.1.1/1.0.0.1/8.8.8.8/8.8.4.4
(Datenschutz: die Betreiber sehen den Namen). Meldet der Netz-DNS „Name
unbekannt“ (NXDOMAIN), wird NICHT weitergefragt. Fällt der interne DNS aus,
kann ein interner Name öffentlich anders aufgelöst werden. Bekannte Hosts schützt known_hosts (abweichender Host-Key →
MITM-Warnung). Seit Build 49 wird einem noch unbekannten Host-Key nicht
automatisch vertraut, wenn die Adresse vom Fallback stammt; interne Namen
gehen nie an öffentliche Server. Die Anfrage selbst bleibt unverschlüsselt
(kein DoH/DoT).

**Maßnahme:** Akzeptiert (vom Nutzer gewünschte Funktion). Für interne Server
IP-Adressen oder einen funktionierenden lokalen DNS verwenden.

---

## Empfehlungen

- Immer eine aktuelle `~/.ssh/known_hosts`-Datei pflegen
- Bei erstem Verbindungsaufbau Host-Key manuell verifizieren
- SSH-Agent nur mit vertrauenswuerdigen Schluesselm laden
- Log-Datei regelmaessig rotieren/loeschen (~/.ssh-easy/ssh-easy.log)
