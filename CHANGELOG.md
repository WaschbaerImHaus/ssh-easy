# Changelog – ssh-easy

All notable changes to this project are documented here.
Format loosely follows [Keep a Changelog](https://keepachangelog.com/en/1.0.0/).

---

## [v0.97] – Build 97
- **Fixed** tunnels to web servers hung (user report 2026-12-18: through an ssh-easy tunnel to phpMyAdmin on nginx in an LXC, single files such as `show-hint.js` and `lint.css` stayed "pending" for minutes, and with them the whole page). Cause: nginx closes idle keep-alive connections after 75 s. ssh-easy did not pass this close (EOF) on to the browser, so the browser sent its next request into the dead connection and waited for its own time limit. Evidence: the nginx log showed that the requests never arrived; with `keepalive_timeout 600s` the browser reused connections successfully after 85 s and 104 s of idle time. Measured with a real sshd and an HTTP server with a 2 s idle timeout: before, request 2 hung for more than 15 s and never arrived; after, the answer came after 1 ms, like with OpenSSH `ssh -L`. An upload of 8 MiB after the server's EOF arrived completely.
- **Changed** tunnel code moved from `src/ssh.go` into the new file `src/ssh_tunnel.go`. A half-close is passed on in both directions (EOF -> `CloseWrite` to the other side, like OpenSSH, without any grace period). On an error, a missing `CloseWrite` or a disconnect, both sides are closed.
- **Fixed** opening a tunnel connection had no time limit, so the browser hung forever on a dead SSH connection. Now 10 s without a sign of life (`DialContext`); as long as data flows, the limit grows along with it, at most to 60 s (`tunnelDialMaxWait`), because on slow lines opening waits behind running downloads.
- **Fixed** temporary accept errors (for example too many open files) no longer end the tunnel silently and for good. The tunnel waits 5 ms, doubling up to 1 s, and tries again.
- **Fixed** keepalive without a reply deadline: on a dead line it waited for the system's TCP timeout, about 15 min on Linux, and all tunnels stayed dead without a reconnect for that long. Now the line counts as dead when a keepalive gets no reply AND no byte has arrived from the server since it was sent; after 2 missed deadlines of 20 s each (like OpenSSH `ServerAliveCountMax 2`, `keepaliveMaxMissed`, `KeepaliveTimeout`) the connection is closed. Without traffic that is 40-70 s after the line broke (interval 30 s); if an upload was running, at most about 90 s. A running download causes no false alarm (`linkActivity` in `src/net_dial.go`). Outgoing data also counts as a sign of life: more than 16 KiB completely sent (`keepaliveSendProofBytes`) extends the deadline, at most 3 times (`keepaliveMaxSendOnlyExtensions`), so a big upload over a slow line (for example an SQL import in phpMyAdmin) causes no false alarm.
- **Fixed** disconnecting during a reconnect left an orphaned connection with tunnel ports still in use. The result of the reconnect is now discarded if the connection was disconnected in the meantime, and `Disconnect` aborts a running reconnect; the aborted reconnect binds no tunnels any more.
- **Fixed** data races on `Connected` (user interface against keepalive) and on the password in memory (disconnect against reconnect). `Connected` and `password` are only read and written under `m.mu`; `Close` runs outside the lock.
- **Fixed** connecting while a reconnect was running: the tunnels of the new connection could stay red for good ("address already in use") and the old password stayed in memory. Now `Connect` ends the old entry first and waits at most 5 s for free ports (`reconnectStopWait`); `registerConnection` releases the old entry, including its password. **Behaviour change:** if a manual connect fails, the old entry including its reconnect is gone.
- **Fixed** `keepaliveFailedFor` only tears down the monitored entry, never a newer one of the same ID.
- **Added** `ConnectedStatus(id)`; key `t` and the list use it. The status page still reads the tunnel rows through `GetStatus`, so errors during a reconnect stay red.
- **Changed** log lines for tunnel errors are throttled: at most one per kind of error and tunnel every 30 s; server error texts are cleaned (`%+q`, 200 bytes).
- **Docs** README: tunnel behaviour (server-side close, dead lines, hint for older versions). Workaround for older versions: `keepalive_timeout 600s;` in nginx; not needed any more with v0.97.
- **Not built** grace period for half-open tunnel connections (as OpenSSH does not have one either); noted in `OPTIMIZE.md`.
- **Tests** 2083 test functions in 143 test files (new `tunnel_*_test.go`, `ssh_keepalive_test.go`, `ssh_review_test.go`, `ssh_disconnect_race_test.go`, `ssh_reconnect_discard_test.go`, `net_dial_activity_test.go`, `tui_connected_race_test.go`).

## [v0.96] – Build 96
- **Fixed** copying from a remote program on Linux (user report 2026-12-13: on Linux Mint, Claude Code started in a shell inside ssh-easy, its text could not be copied). ssh-easy writes OSC 52 (copy from the server, e.g. from Claude Code or vim) to the clipboard with `xclip`, `xsel` or `wl-copy`. The old library looked for these tools only at program start. If they were missing (the default on Linux Mint), the sequence was passed on to GNOME Terminal (VTE), which does not support OSC 52 and silently drops it, so nothing was copied and nothing was said.
- **Changed** Linux clipboard (new `src/clipboard_tool.go`, `src/clipboard_system_unix.go`; Windows and macOS unchanged, `src/clipboard_system_other.go` still uses `atotto/clipboard`): the tool is looked up on **every access** (own `PATH` search, absolute entries only), so a freshly installed `xclip` works without restarting ssh-easy. Order: `wl-copy` when `WAYLAND_DISPLAY` is set, otherwise `xclip`, then `xsel` when `DISPLAY` is set; under XWayland it falls back to `xclip`. The text goes through stdin only, with a 2 s time limit and its own process group.
- **Changed** protection against a frozen session: after a time limit, or without a graphical session, copying is switched off for the rest of that terminal session (no further tool calls, the output keeps flowing). The sequence is still passed on to the terminal (kitty, WezTerm and foot handle OSC 52 themselves).
- **Changed** pasting (`Shift+Insert`, form fields, `F4` editor) uses the same lookup on Linux.
- **Added** hint: if the last copy attempt of a terminal session failed because the tool is missing, the status page shows after the session ends "Copying from the server needs xclip, xsel or wl-clipboard (sudo apt install xclip)"; on pure Wayland it says "... needs wl-clipboard (sudo apt install wl-clipboard)" instead. A later success (tool installed) withdraws the hint. Both texts exist in all 41 languages.
- **Changed** log: one line per terminal session with the reason (cleaned, shortened), never the copied content.
- **Docs** README: copying on Linux (needed tool, takes effect without restart, hint), workaround without installation (hold `Shift` while marking text in full-screen programs with mouse mode, then `Ctrl+Shift+C`) and short Claude Code tips.
- **Known issue** the status page does not show `errorMsg`/`successMsg` at all (for example "terminal session ended" and terminal errors stay invisible); listed in `BUGS.md`.
- **Known issue** `Ctrl+V` in form fields (bubbles/textinput) still uses `atotto/clipboard` on Linux, with the tool search only at program start (low); listed in `BUGS.md`.
- **Tests** 2005 test functions in 132 test files (new `clipboard_*_test.go`).

## [v0.95] – Build 95
- **Changed** file manager, direct transfer server 1 -> server 2 (user wish 2026-12-09: "the window for direct or not is already annoying, offer it only from 10000 files or 1 GB of data"): the **risk notice** now appears only for jobs of **10,000 files or more, or 1 GiB or more** (both limits inclusive; constants `directPromptMinFiles` / `directPromptMinBytes` in `src/filemanager_direct_offer.go`). Below the threshold there is no window, no pre-check, no command on server 1 and no agent: the job runs silently via this PC, with exactly one log line ("Direktweg nicht angeboten: N Dateien, X Bytes unter der Schwelle ... - über lokal"). New fallback reason `directBelowThreshold` without a UI text; the route display shows "via local".
- **Changed** counting for the threshold: only entries that would really be transferred directly count. Before the scan result is judged, `awaitDirect` checks the candidates (`directCandidates`: `lstat` over the own target connection only, no command, no agent); top-level targets that already exist go via this PC anyway and do not count. `directCandidateSize` counts only entries below candidates, without "A"/"a" collision pairs and their subtrees, regular files and symlinks only (rsync does not transfer pipes and devices); symlinks count with 0 bytes, bytes count regular files only (no overflow, never negative). `copyTally` (`src/filemanager_scan.go`) is now the shared counting for `assemble` and `directJobSize`, no change in behaviour.
- **Changed** log lines: without any candidate the log says "Direktweg nicht angeboten: 0 neue Ziele (N oberste Einträge, Ziel vorhanden oder nicht prüfbar) - über lokal"; below the threshold it says "... N Dateien, X Bytes für den Direktweg unter der Schwelle ... - über lokal".
- **Changed** from the threshold on, the job remembers the offered candidates (`directOffered`); `runDirect` takes only the intersection of a fresh check and the offer (`directIntersect`), because the user agreed to the shown scope only.
- **Known issue** if the notice stays open for a long time, the state from the end of the scan is copied: new files are not copied along, vanished ones end as errors. With `F6` nothing is deleted wrongly, as only verified entries are deleted and `removeMovedDirs` only runs `rmdir`.
- **Changed** flow for different accounts: `Enter` starts the copy at once with a gate, the job is scanned first, then the threshold decides. From the threshold on the UI receives a `directOffer` event, followed by the waiting dialog / pre-check, the risk notice and the answer at the gate. The agent is still handed to server 1 only after `j`/`y`. Consequence: for big jobs the notice appears after the scan. `q`/`Esc` in the notice cancels the copy ("cancelled"), nothing is copied.
- **Unchanged** same account (same host, port and user): direct on the server itself, without notice, regardless of size.
- **Tests** 1941 test functions in 125 test files.

## [v0.94] – Build 94
- **Added** file manager, `F5`/`F6` from server to server: **direct transfer** (user wish 2026-11-15 and 2026-12-07). Instead of sending every byte twice over the line of this PC (download from server 1, upload to server 2), server 1 sends the data itself: `rsync` runs on server 1 and connects to server 2 over SSH. Login works only through a **restricted agent** that ssh-easy forwards to server 1 (pure Go, all four platforms, never the system agent): exactly ONE key (the key file ssh-easy itself used to log in to server 2), a signature only after `session-bind@openssh.com` to exactly the host key of server 2 and only for a login request of the user of server 2, at most 2 signatures per grant, 2 minutes. A grant is closed as soon as rsync's login is done, on `Esc` and at the end. Before EVERY start a **risk notice** appears (`j`/`y` direct, `n` via this PC, `q`/`Esc` cancel, `Enter` does nothing, nothing is stored): root or programs of your own account on the source can log in to the target during the transfer and set up permanent access there (for example add their own key); confirm only if you trust the source. The agent is handed to server 1 only after `j`/`y`
- **Added** direct transfer, requirements and fallback: rsync 3.1.0 or newer on both servers, OpenSSH 8.9 or newer on server 1 (earlier versions have no `session-bind`, user decision 2026-12-04), Linux servers with command execution, server 2 logged in with a key file (not a password, not the system agent), the host key of server 2 in your `known_hosts`, and `Esc` really stopping a command on server 1 (kill check). If a condition fails, the copy starts at once over this PC and the result names the reason (also: sshd on server 1 forbids agent forwarding, server 1 cannot reach server 2, target path contains one of `*?[\`, probe connection failed). Server 1 gets only a private job folder `~/.ssh-easy-xfer-<random>/` (mode 0700, files 0600: file list, `known_hosts` with the host key of server 2, own `ssh_config` with `StrictHostKeyChecking yes`); it is deleted at the end, after errors and after `Esc`. The command line is fixed (no user or server data in it), `rsync -s` hands the target path to server 2 without any shell
- **Added** direct transfer on the **same account** (same host, port and user): `rsync` copies on the server itself, without SSH and without agent, therefore without risk notice
- **Added** direct transfer, verification: rsync's exit code and output decide nothing. Afterwards ssh-easy checks the target over its OWN SFTP connection (every file regular with the same size, directories are directories, symlinks are symlinks; progress "Verification at target: N of M directories checked"). Missing or differing entries are copied again over this PC (the display switches), a pure modification-time difference is set afterwards over SFTP. With `F6` only verified files are deleted in the source (never `--remove-source-files`). `Esc` ends rsync (TERM, then KILL) and the job folder is removed; what has been transferred stays at the target and is not counted. Entries whose target already exists, and siblings that differ only in case, always go the old way over this PC with the usual questions
- **Added** the progress window shows the route of every transfer: **"via local"** (data passes through this PC) or **"via remote"** (server to server, or copy on the server on the same account); the display changes on a partial fallback, the result names both parts ("via remote: N, via local: M")
- **Changed** file manager: a question about overwriting no longer stops everything. Conflicts wait in a queue (at most 100,000, then back-pressure) and are asked one after the other in the order of collection while all other entries keep copying in the background (the progress keeps running, the dialog shows the number of waiting questions). "All", "None", "all if newer", "all if larger" also apply to entries already waiting; the target is checked again with `lstat` right before overwriting; `Esc` in the question cancels the whole operation as before. Directories are finished (permissions, deleting the source with `F6`) only after the waiting entries are done. Names that differ only in case (README/readme) also go through the queue
- **Fixed** file manager: existing target directories got a new modification time instead of the one of the source; now they receive the source time (time only, never the permissions, as they are not ours). Not after `Esc`
- **Fixed** file manager: errors while setting time or permissions at the target (NAS with ACLs, cloud SFTP, `setstat` forbidden) were silently dropped; now they are counted and the result says "Time/permissions not applied for N entries (target refused)"; the log gets at most 2 lines (first error and total) even with 300,000 files
- **Fixed** file manager: the progress bar jumped back after a question about overwriting
- **Added** 28 new texts in all 41 languages (route, risk notice, reasons for the fallback, verification, queue, time/permissions notice)
- **Security** own audit before the release found 4 problems in the direct path, all fixed before publishing: (1) the probe connection to server 2 had already received the agent before the risk notice (now the agent is released only after `j`/`y`, the pre-check runs without it); (2) a target path with `*`, `?`, `[` or `\` would have been expanded by the receiving rsync (such targets go over this PC); (3) the notice understated the risk (permanent access is now named); (4) `F6` to targets that ignore case: siblings "A"/"a" would have ended up in one entry (they go over this PC). Remaining risks (shared window connection, Unicode normalization at the target) are listed in `SECURITY_RISKS.md`
- **Security** direct transfer, top-level target directories: the review before the release found that a third party who may write into the target directory (group-writable, no sticky bit) could pre-create the top-level directory or swap it after rsync; the following `setstat` (follows symlinks) could then change the permissions of foreign files (reproduced: a private key `~/.ssh/id_ed25519` became 0644, `~/.ssh` became 0755), and `F6` could delete a source whose content had been replaced at the target. Fix: ssh-easy now creates every top-level target directory itself over SFTP, exclusively, before rsync starts (never adopting an existing one), remembers its owner UID and sets mode 0700. Before setting permissions afterwards, before `finishDirs` and before `F6` deletes the source, a fresh check runs (own real directory, own UID, no write permission for group or others); if it fails, the subtree is left untouched and `F6` keeps the source. Findings of a foreign owner do not count as verified. Empty claims are removed after `Esc` or when rsync never ran. Remaining risk (swap between the check and `setstat`, LOW, same as the path via this PC): `SECURITY_RISKS.md`
- **Fixed** direct transfer, permissions: the verification now also compares permissions. When rsync ended with exit 23 (modification time could not be set), files could be left at mode 0600; the permissions are now set afterwards like the time. setuid, setgid and sticky bits are removed like on the path via this PC (rsync `-p` had transferred setuid). The log says "Direktweg: Änderungszeit bei N Dateien, Rechte bei M Dateien abweichend - wird nachgesetzt"
- **Fixed** the kill check (`probeBulkKill`) could fail once right after an sshd restart (it showed up even without load): sshd sends its own `killpg` before the child has called `setsid`, so the first signal was lost. The signal is now repeated with `want-reply` and a back-off (`repeatSignal`), and a second attempt follows after a temporary failure. Before: 10–12 of 60 runs failed, now 0 of 60. The log line of a second attempt names the reason of the first one
- **Fixed** file manager, `Esc` during the bundled delete (`rm`): with a very early `Esc` the KILL could get lost, so `rm` kept deleting although the result said "cancelled" (E2E before: 3 of 120 runs, now 0 of 120). KILL is now repeated until the command ends or a deadline passes. `Esc` during rsync sends TERM until delivery is confirmed, then KILL; `Esc` while the agent is being forwarded no longer starts rsync
- **Tests** 1914 tests in 124 files
- **Known issues** see `BUGS.md`: directories stay at mode 0700 when verification reading and the single check both fail twice, or for source directories created while the transfer runs; `F6` cancelled with `Esc` leaves the modification time of source directories changed by the deletion

## [v0.93] – Build 93
- **Added** file manager: free disk space at the right end of the bottom border line of each panel, like in mc, e.g. `87G/196G (44%)` (free/total, space available to normal users, base 1024, rounded down, one decimal below 10). Servers: SFTP extension `statvfs@openssh.com` (OpenSSH); without the extension nothing is shown and nothing is asked, no exec and no `df`. If the request fails despite the extension, the display stays off for that connection; implausible values (zero blocks, more free than total, overflow) hide it once. Local PC: `statfs` on Linux, `GetDiskFreeSpaceEx` on Windows (no error dialog for empty removable drives, `SetThreadErrorMode`); other systems show nothing. The value is read in a separate command after each successful listing (the listing never waits for it, at most one request per panel) and read again after a reconnect. The numbers are computed from the block counts with overflow checks, not with the unchecked helpers of `pkg/sftp` (user wish 2026-11-30)
- **Added** file manager: list filter. Menu `F9` -> Left/Right -> "Filter …": shell patterns `*`, `?`, `[...]`, case-insensitive, several patterns separated by `;`, a pattern without wildcards matches as a substring (`rechnung` finds `2026-rechnung-03.pdf`). Directories and `..` always stay visible. Empty input + `Enter` removes the filter, `Esc` cancels; an invalid pattern keeps the dialog open. The panel shows `Filter: *.jpg (5/9)` at the left end of the bottom border line (it takes precedence over the free space). The filter applies per panel until the file manager is closed and is not saved. Hidden entries lose their mark; `F3` to `F8` and `*` only ever act on visible entries (user wish 2026-11-30)
- **Added** file manager: select by pattern. `+` selects a group, `-` deselects a group (also in the File menu, next to `*`), same pattern rules as the filter. Files only; a pattern ending in `/` matches directories only (user decision 2026-12-01, like mc). `..` and hidden entries are never marked; no match shows "No matching entries"
- **Added** file manager: automatic re-reading of the panels (menu Options -> "Automatically reread", on by default, user decision 2026-12-01; saved as `file_manager_auto_refresh_off`, not part of the export). Interval: 10 x the measured read time, at least 5 s and at most 60 s; a read time above 15 s switches it off for that directory until the next manual read. It pauses while a dialog, menu, viewer, editor, copy or delete is open. It never reconnects and never opens a password dialog; a lost connection is reported once, then the panel rests until `Ctrl+R`/`Enter`. The local PC is re-read the same way (user wish 2026-11-30)
- **Changed** file manager: cursor rule for every re-read of the same directory (`Ctrl+R`, automatic re-read, and now also the reload after `F4`/`F5`/`F6`/`F7`/`F8` and after the password reconnect): the cursor stays on the same file in the same screen row; if the file is gone, it moves to the entry that follows in the sort order, or to the last entry; the scroll offset stays within the list. Marks are kept by name and kind (a file replaced by a directory of the same name loses its mark)
- **Added** 15 new texts in all 41 languages (filter, group selection, automatic re-read switch and messages)
- **Fixed** file manager: with an active filter the cursor could land on the wrong entry after reloading a directory (`F4`-`F8`), because the name was searched in the unfiltered list but the index applied to the filtered one; the reload now searches the visible list
- **Fixed** `formatSpaceSize` rounded extreme values up (`MaxUint64` showed `16E` instead of `15E`); it now calculates with integers only and always rounds down
- Security audit and code review of the new code found nothing exploitable; data from the server (statvfs values) is treated as untrusted

## [v0.92] – Build 92
- **Added** file manager, `F8` on servers: deleting is bundled into ONE command, `xargs -0 rm -rf --one-file-system --`, over an exec channel of the same SSH connection (user decision 2026-11-16). It is used only on Linux with GNU `rm`, and only after a one-time check per connection that `Esc` can really stop `rm`: a harmless test command must end with signal KILL on exactly this path (`ForceCommand`, `command=` in `authorized_keys` and OpenSSH older than 7.9 refuse signals, so they keep the old way). Before the first real `rm` on a connection a dry run with a single check file (`.ssh-easy-probe-<hex>.tmp`) proves that `rm` and SFTP see the same tree (the file must be gone afterwards, otherwise `rm` is locked for the connection); the check file also goes along in the real call. The top-level entries are checked exactly as before, the per-subdirectory chain check is done by GNU `rm` itself (it never follows a symlink). Whatever is left afterwards (no permission, mounted file system) is deleted by the old way with the old error messages. Dialog "Deleting on the server …", result "Deleted on the server" (no number); the entry limit `copyMaxEntries` does not apply on this path. Measured against a real OpenSSH 10.2: 50,000 files deleted in 105 ms; `Esc` with 240,000 entries really stops `rm`; `ForceCommand`/`command=` lock `rm`; a different tree via bind mount locks `rm` before anything is deleted. Two new texts in all 41 languages
- **Added** file manager, `F5`/`F6` with a server as target: all directories below a newly created directory X are created with one `xargs -0 mkdir -m 0700 --` (from 8 directories on, GNU or uutils `mkdir`, X must be mode 0700). After exit 0 an `lstat` check over SFTP confirms the result, otherwise each directory is created the old way. A foreign, already existing directory is only adopted by the fallback if it has mode 0700 and the same UID
- **Added** file manager: `find` gets a new attempt after reconnecting (user wish 2026-11-16). A failure counter per file manager window (`fastScanBudget`) replaces the plain "switched off" flag: after 2 failures, or after 3 network drops, the fast path stays off until the file manager is closed. A liveness check (`keepalive@openssh.com`, 3 s) tells a network drop (does not count as a failure) from a hanging `find`; `Esc` never counts. Known gap: `Esc` on a hanging command followed by a reconnect before the grace period ends can cost at most one extra attempt
- **Changed** the pre-check of the exec commands takes at most 5 s per connection and is skipped when the `find` fast path is already switched off
- **Changed** `chmod` is deliberately NOT bundled: it brings no time gain (it already runs in parallel) and would be a security step back (`chmod` follows symlinks on the command line)
- **Fixed** the copy window always showed the last file instead of the current one (user report 2026-11-30). Cause: the name was set while handing work out to the 32 workers, not when a transfer began. The dialog now shows the most recently started file that is still running, updated at most every 100 ms; at the end no name is shown
- **Fixed** the lower part of the screen sometimes moved up by 2 lines (sometimes 1 character to the right) when a file name was unlucky (user report 2026-11-30). Cause: lipgloss measures width by grapheme cluster, terminals (VTE, conhost) count per character (`wcwidth`). Emoji with skin tone, ZWJ families, variation selectors, flags and Indic vowel signs therefore have different widths. The name is on screen twice (panel row and info line), both lines wrapped and the terminal scrolled 2 lines. In display and log such characters now become "?" (`sanitizeFileName` → `displaySafeText`); the real names stay unchanged for all operations. Umlauts, accents, CJK and box-drawing characters stay. Price: in Indic scripts some vowel signs become "?". Before: 455 faulty lines in the test views, now 0
- **Security** file manager, `F8` and `F5`/`F6` with `xargs -0 rm`/`mkdir`: an ancestor directory could be swapped for a symlink between the SFTP check and the `rm` (reproduced: a foreign tree, `/etc/ssl`, was deleted), because the kernel resolves an absolute path only when `rm` reaches that argument. The fixed command no longer receives absolute paths: it first reads the base directory from stdin, enters it with `cd -P`, proves with `pwd -P` that it stands in exactly that directory (otherwise exit 92) and, for `rm`, that the check file is really there and is no symlink (otherwise exit 93); only then it runs `exec xargs -0 rm -rf --one-file-system --` with relative `./name` paths (`mkdir` likewise). Exit 90 to 93 mean "nothing was executed"; 92 and 93 lock the bundle for the connection. After `rm`, every entry is checked again (`lstat`) together with the panel directory; if that check fails, each entry counts as a race (`errDeleteRace`) and nothing else is touched. Verified with dash, bash, zsh, fish, tcsh/csh and BusyBox (BusyBox `rm` has no `--one-file-system` but never gets the `rm` bundle anyway). Details in `SECURITY_FIXED.md`
- **Changed** display width, extended: a fast-path table (`displayFastRanges`) of characters with a known width skips the expensive per-cluster check; the check runs per grapheme cluster; Devanagari virama + ZWNJ (for example "हिन्दी") and leftover Hangul leading jamo become "?"; the start and end of a name are guarded against joining with neighbouring characters (`guardDisplayEdges`)
- **Performance** viewer (`F3`): the lines are now prepared inside the loading command instead of in the user interface thread, and loading can be cancelled. 16 MiB of German text: 689 ms to 23 ms; Hindi: 3.1 s to 765 ms
- **Fixed** viewer (`F3`): the search now runs on the raw and on the displayed lines (positions are mapped back correctly after lower-casing), and tab stops and wrapping count terminal cells like the terminal does (before, Thai tone marks shifted the tab stop)
- **Known issue** the `F4` editor (`editRuneDisplay`) has the same width problem for file contents; see BUGS.md. Combining accents after a letter might still shift by one cell in the old conhost (only checkable on Windows)
- **Tests** 1467 tests in 93 files (18 new test files for the fast-path budget, exec bundle incl. real-shell and guard tests, progress, display and viewer)

## [v0.91] – Build 91
- **Fixed** closing the window with the X button on Windows did not install a downloaded update (`q` did). Cause: `AllocConsole` (needed for the correct taskbar icon) resets the process's console control handler table, and Go's own handler had been registered before it, so nobody registered a new one. Windows therefore ended the process at once when the X was clicked, since Build 35: no disconnect, no cleanup of the `F9` copies, no saving of font and window size, no update, not even a log line. ssh-easy now registers its own handler after `AllocConsole`: the close event (and logoff/shutdown, which Windows probably never delivers to ssh-easy because it loads `user32.dll`) is handled like `SIGTERM` and take the same orderly exit as `q` (the log says "Konsolen-Handler registriert"). `Ctrl+C` and `Ctrl+Break` are unchanged. The assumption in Build 87 that the signal reached the program was never checked on Windows and was wrong. Confirmed on Windows 11 for the X button in the main menu; the file manager, SSH sessions, Windows Terminal vs. conhost and `Alt+F4` are still to be checked
- **Added** the update check repeats every 6 hours as long as no update is waiting (before: only at startup), so a release that appears while ssh-easy is running is found. A stale timer is ignored (no duplicate checks when auto-update is toggled), nothing is searched while quitting, and an update that is already downloaded and verified is not replaced by a newer one (the next start finds that)
- **Added** log lines: the start line names version, system and process ID ("ssh-easy v0.91 gestartet (os/arch, PID n)"), the end line carries the PID, every update check logs its result, and `ApplyOnExit` says "Kein Update vorgemerkt" or "Auto-Update aus, nichts installiert" once per quit
- **Docs** README: on Windows PowerShell 5, `Get-Content` shows the UTF-8 log wrongly ("Ã¼" instead of "ü"); use `Get-Content $env:USERPROFILE\.ssh-easy\ssh-easy.log -Tail 40 -Encoding UTF8`
- **Note** the planned bundling of bulk operations via exec and the retry of `find` after reconnecting move to Build 92, server-to-server direct transfer to Build 93 (Build 91 is a bugfix build)

## [v0.90] – Build 90
- **Added** much faster collecting before copying and moving (user report: 30,000 empty directories, "counting took forever"). A server source is read with ONE `find` command over a separate channel of the same SSH connection (start paths NUL-separated through stdin, never on the command line). The answer is validated field by field and limited in size, entries, depth and time, and compared with a small sample read via SFTP (up to 16 entries by `Lstat`, up to 8 directories by `ReadDir`). On any doubt (no `find -printf` as on BusyBox, no permission to run commands, a different view of the file system, error output, limit hit) it falls back to parallel SFTP reading with up to 32 workers; the checks, limits and order of messages stay the same as before. Measured at about 30 ms latency: 30,000 directories take 0.34 s with `find` and 119 s with parallel SFTP; before, they were read one after the other, far slower still. `Esc` ends collecting at once. The local PC never uses the fast path
- **Added** progress display while collecting ("Collecting … N files, M folders") and, when moving, while the empty source directories are removed ("Removing empty source folders … n/m"); both lines wrap instead of being cut off
- **Added** moving (`F6`) on the same account (same host, port and user, also with two different connection entries; user decision): the server renames instead of copying. It never replaces an existing target, a check file proves that both connections see the same file system, any error falls back to copying, and a different user is always copied. New result texts "“name” moved" / "N entries moved"
- **Added** reconnecting after a lost connection: a file manager panel reconnects once at the next reading (`Enter` into a directory, `Ctrl+R`, reload after copy/delete/create), also when only the SFTP session dies. A password dialog asks if needed; the password is used for that one attempt and never stored. `known_hosts` stays mandatory, nothing repeats by itself, interrupted copies are never resumed
- **Added** editor (`F4`): paste (`Ctrl+V`, `Shift+Insert`, `Ctrl+Insert`) also into the input lines (search `F7`, replace `F4`): first line only, control characters dropped, Tab becomes a space, length limit kept, an untouched preset is replaced. Not in yes/no dialogs
- **Added** file `LICENSE` (MIT, Copyright (c) 2026 Kurt Ingwer); the READMEs link to it
- **Added** backup signing key for key rotation: the program trusts a signature from the main key or from any embedded backup key (`releasesig.VerifyAny`, `ParsePublicKeysHex`). Embedded keys are checked: points of small order and non-canonical keys are rejected (`releasesig.ValidPublicKey`; before, such a key would accept a forged signature)
- **Added** optional Authenticode signing of the Windows executables and setups in `build.sh` (`osslsigncode`, SHA-256, RFC 3161 timestamp, verified afterwards; also `Uninstall.exe` with NSIS 3.08 or newer). Skipped without a certificate, a wrong set-up stops the build at the very start. The signing password is taken out of the environment at once; `SSH_EASY_CODESIGN_PASSFILE` is preferred
- **Changed** moving removes the empty source directories level by level in parallel and only with `RemoveDir` (rmdir), never a file. Symlink targets in the panel lists are checked in parallel (32 requests). Deleting (`F8`) reads in parallel beforehand; checking and deleting stay one entry after the other, and the whole directory chain is checked again when entering every directory
- **Changed** internal: `fmDeployMu` and `fmFreshConnection` are now `deployMu` and `freshConnection` (also used by the main flow); `ssh_manager.go` is gofmt-clean
- **Fixed** cancelling (`Esc`) while collecting counted as success
- **Fixed** dialog lines over a wide (CJK) background were one column too wide (`overlayAt` replaces a wide character that is cut at the right edge of the box by a space)
- **Fixed** `build.sh`: `osslsigncode` does not write into an existing file, so the signature could never succeed; it now writes into a private temporary folder next to the file and replaces the original from there
- **Checked** the key scripts (`authorized_keys`) under fish, tcsh and csh as login shell: no error, new regression test
- **Security** hardening from the audit (details in `SECURITY_FIXED.md`): the whole directory chain is checked again during deletion; the clean-up when moving uses `RemoveDir`; the `find` result is checked against a sample; `Esc` and the time limits of the fast path no longer depend on the server (an idle watchdog already runs while the channel is opened; after a hanging channel, an idle or a time limit the fast path is skipped for that connection until the end of the session, and a reconnect of the panel keeps it skipped); start paths are validated (no `-delete`); weak signing keys are rejected; the signing password stays out of child processes
- New texts (collecting, removing source folders, moved, reconnect dialog and messages) in all 41 languages

## [v0.89] – Build 89
- **Added** file manager editor (`F4`): paste from the clipboard with `Ctrl+V`, `Shift+Insert` and `Ctrl+Insert` (user request; `Ctrl+Insert` usually means "copy" elsewhere). Works on Linux/macOS terminals (`ESC[2;2~` and `ESC[2;5~`) and on Windows. Line endings CR and CRLF become LF; control characters except Tab and LF are removed, also for a paste reported by the terminal (bracketed paste). A paste that would make the file larger than 16 MiB (counted in bytes, CRLF files count double) is refused with a message; a clipboard larger than 64 MiB is refused early. Only in text mode: in the file windows `Ctrl+Insert` still marks, in the hex mode, help, dialogs and input lines paste does nothing. New help line in `F1`
- **Fixed** closing the window in an emergency on Linux (`kill -TERM`, window closed during an open SSH terminal): the terminal could stay in raw mode. The new order is restore, update, clean up, save, disconnect last. Afterwards the emergency path waits for the normal exit within the remaining time; if it does not come, the terminal is restored a second time and, on Linux/macOS, a reset sequence is written (bracketed paste off, leave the alternate screen, mouse modes off, show the cursor; limited to 250 ms), then the program ends. Total budget 2.5 s (Windows 2.25 s), still under 3 s
- **Fixed** a hanging disconnect no longer keeps the local clean-up from running (local copies of F9 "open" stayed behind until the 24 h clean-up): clean-up and saving now run before the disconnect
- **Fixed** removing and checking an SSH key in `authorized_keys` no longer aborts when the file contains Latin-1 characters (for example a comment "Müller" on a UTF-8 server) or a NUL byte: every `grep` in the scripts runs with `LC_ALL=C` and `-a` (checked with GNU grep and BusyBox grep)
- **Changed** the error when the remembered file manager choice cannot be saved now also appears at once in the message line of the file manager (user decision). It survives the connection set-up and the password prompt; another error takes precedence. As before, it also shows in the connection list after closing
- **Changed** editor display: the line and paragraph separators U+2028/U+2029 are shown as "?" (the content is unchanged and saved as it was), so that terminals do not break the line there
- **Changed** `watchCloseSignals` now calls `onSignal` before the first log entry (a slow log write can no longer delay the "closing requested" flag)
- One new text (message when pasting is refused) and one extended help text in all 41 languages

## [v0.88] – Build 88
- **Fixed** closing the window in an emergency (X button, Alt+F4, SIGHUP while the normal exit does not come in time) now works in a safer order: first the terminal is restored, then the downloaded update is started, and only after that are the connections disconnected, cleaned up and the sizes saved – all together within one shared time limit (750 ms). Before, a hanging connection could hold back the update until Windows ended the program
- **Fixed** when ssh-easy is ended during an SSH session (X button, `kill`), the shell is no longer left in raw mode (no echo, no line editing); the terminal is restored first
- **Fixed** on Linux, closing the window no longer sometimes ends with exit code 1 or an error message: the "closing requested" flag is now set at once when the signal arrives, before the user interface is asked to quit
- **Fixed** update helper: a setup folder that the helper is just using is no longer deleted too early after a quick restart (the folder is touched when the helper starts, so the 10 minute clean-up period counts from then)
- **Fixed** update helper: the folder check compares exactly (case counts, also on Windows). Unicode folding such as the long s (U+017F) for `s` or the Kelvin sign (U+212A) for `K` is no longer possible
- **Changed** log: after starting the setup the log now says "update helper started" instead of "installed", because the installation (UAC) is still pending at that moment
- **Fixed** an error while saving the remembered file manager choice is now shown – after closing the file manager, in the connection list. The connection is still opened
- **Fixed** the import (`I`) now saves under the configuration lock, so a parallel change (for example the window size) is no longer lost
- No new texts

## [v0.87] – Build 87
- **Fixed** a downloaded update is now also installed when you close the window with the X button or with Alt+F4 – also during an SSH session, on Windows (classic console and Windows Terminal) and on Linux (closing the terminal window). Before, only `q` installed it. Causes: on Linux the closing signal (SIGHUP) was not caught, so the program ended at once; on Windows the system ends the program about 5 seconds after the close event, Bubbletea drops the signal while the SSH terminal runs, and the administrator prompt (UAC) of the setup could not be answered in time
- **Added** on Windows ssh-easy starts a short helper for this (`ssh-easy --install-update …`, no window): it waits until the main program has ended, checks the downloaded setup again (signature-checked hash, folder, file name) and then starts it with the UAC prompt. If the window is closed, disconnecting, cleaning up and saving the sizes now run within a few seconds
- **Changed** limit: when Windows logs off or shuts down it gives programs no chance to react; the update is then installed at the next regular exit
- **Fixed** an error from the user interface no longer skips the exit tasks (disconnect, cleanup, saving, update); before, the program ended at once with exit code 1
- **Added** new switch `v` "Remember connection" in the menu (`m`), off by default. When on, the connection you last opened with Enter and the last choice left/right in the file manager are saved at once and preselected at the next start. Switching it off deletes the remembered values. A deleted connection in a remembered choice is ignored. The values are not part of the export
- **Changed** `r` (reset window and font size) now always deletes the remembered selection as well. Without a controllable console (Linux, Windows Terminal) only the selection is deleted, with a short note
- **Changed** file manager: only one entry "File manager", shown only when at least one connection exists. The pure local file manager without a saved connection is gone (use *Local PC* as one side)
- **Changed** file manager choice: no placeholder "(not selected)" any more, left and right. The cursor starts on the first entry (or on the remembered choice). The right side offers "(none)" for a single panel (as before the separate "one connection" entry); with exactly one connection the right side is still asked so that copying between server and PC stays possible
- **Fixed** saving the auto-update switch, the language, the file manager options and the font size now runs under the configuration lock, so a parallel change is no longer lost
- **Removed** unused texts; 7 new texts in all 41 languages

## [v0.86] – Build 86
- **Changed** automatic SSH key: after EVERY successful login, a connection that has no key of its own now gets one without asking – also after a login through the SSH agent or with another key from `~/.ssh`, in the main flow and in the file manager (user decision). Before, this only happened after typing a password, so many connections stayed on "password". The new file `~/.ssh/id_ed25519_<host>_<user>` (`_2`, `_3` … if the name is taken) has **no passphrase**
- **Added** "remember and pause": after you remove the key in the status view (`r`, then `j`/`y`) and after 2 failed attempts, that connection gets no automatic key any more. A login with a typed password tries again and turns the automatic key back on. The two new fields (`AutoKeyOff`, `AutoKeyFailures`) are not part of the export, and an import that replaces a connection keeps the local values
- **Changed** every connection gets its own key file (`_2`, `_3` …). A key that another connection still uses is not deleted from the PC when you remove it, and – with the same host and user – not from the server either
- **Changed** the own key is tried before the SSH agent. After a new key was deployed, the remembered old login method is forgotten
- **Changed** connection list: after `c` the cursor stands at the end of every field, and long names are shortened so that " #N" fits into the 50 characters
- **Fixed** `c` and `e` changed tunnels silently: a tunnel 8080→80 became 8080→8080, and switched-off tunnels were on again. Target port and on/off state are kept now
- **Fixed** `e` and saving lost the SSH key; key, login method and creation date are kept now
- **Fixed** removing the key failed (error, key stayed) when it was the only entry in the server's `authorized_keys`
- **Fixed** `authorized_keys`: no duplicate entries any more; a missing line break at the end of the file no longer glues the new key to a foreign line; permissions are set to 700 (`~/.ssh`) and 600 (file)
- **Fixed** saving the configuration now runs under a lock and writes only its own fields, so nothing is overwritten by a parallel save – including the remembered last path of the file manager
- **Fixed** file manager: messages no longer overwrite each other and are not lost when the file manager is closed
- **Fixed** "remember and pause" did not take effect during the running session: after a failed attempt the list is now reloaded, and before every automatic key deployment the connection is checked afresh against the saved configuration. Before, an edit with `e` also reset the failure counter
- **Fixed** `authorized_keys`: a commented-out key (`# ssh-ed25519 …`) no longer counts as present; the deployment then appends an active line
- **Fixed** removing a key: an old temporary file can no longer overwrite `authorized_keys` (for example when `/bin/sh` is bash)
- **Fixed** removing a key on BusyBox servers (routers, NAS, Alpine) with a full disk could empty or truncate `authorized_keys`, because BusyBox `grep` hides write errors. The lines are now compared before the file is replaced; on a mismatch it aborts and leaves the file unchanged. This bug existed before Build 86
- **Fixed** the error message no longer shows "failed" twice

## [v0.85] – Build 85
- **Changed** connection list: `c` (copy connection) now also takes over the host, so the copy can be saved right away. The cursor starts in the name field, as with `n`. SSH keys are still not taken over

## [v0.84] – Build 84
- **Added** connection list: `m` shows or hides the menu (the key help at the bottom). It is hidden at start and only the hint `m:Menu` is shown; all keys work either way. The menu stays at the bottom, with the auto-update switch as its last line. Messages of the update check stay visible while the menu is hidden
- **Added** connection list: `c` creates a new connection as a copy of the selected one. Name, port, user and tunnels are taken over, the host field is left empty (and focused) and no SSH key is taken over. The name gets ` #2` appended, or the next free number (` #3`, …); copying `web #2` gives `web #3`
- **Added** connection list: `r` resets window and font size to the size the console had at start (the system default) and removes the saved values. Without a controllable console (Linux, Windows Terminal) a short note is shown
- **Changed** window and font size are now saved as soon as they change – in the list every 2 seconds and during an SSH session as well – instead of partly only when quitting. Closing the window with X during an SSH session no longer loses them
- **Removed** README: the `g` key (generate SSH key) was documented but has not worked for a long time; the description was removed
- **Changed** status view: `r` (remove SSH key from the server and from this PC) now asks first; only `j`/`y` removes the key, any other key cancels. Before, a single key press removed it – and `r` now means "reset" in the connection list
- **Fixed** settings could be lost when two things saved at the same moment (for example the window size during an SSH session and the SSH key right after a password login); saving is now serialized
- **Fixed** Windows Terminal: the font size is not controllable there; it is no longer read, saved or "reset" (it could overwrite the font size of the normal console window)
- **Changed** a window or font size equal to the system default is saved as "default" (0) instead of as fixed numbers, so `r` stays effective and later changes of the console defaults apply

## [v0.83] – Build 83
- **Fixed** Windows setup: updating could leave the old version installed while reporting success (for example Build 81 stayed after installing Build 82). This happened whenever the old `ssh-easy.exe` was still running or still closing during the installation – which is the normal case for the automatic update, because ssh-easy starts the setup while it exits. The setup now writes the program directly as `ssh-easy.exe`, moves a running old version aside (`ssh-easy.exe.old`, removed later), waits up to 30 seconds for a locked file (3 seconds and then a *Retry/Cancel* question when run with its window), and fails with an error code instead of reporting success if it still cannot replace the file. Leftovers of earlier failed installations are removed
- **Fixed** Windows setup: the old uninstaller is now really waited for; before, it could run in parallel and delete files of the version that was just being installed. It now also runs only after the setup knows it can replace the program, so cancelling (or a file that stays locked) leaves the old installation fully intact, including Start menu entry and *Apps & Features* entry
- **Fixed** Windows setup: *Apps & Features* always showed version "0.15.0 (Build 15)"; it now shows the real version

## [v0.82] – Build 82
- **Added** connection list: new entry *File manager (one connection)* above *File manager (two connections)*. It asks for a single connection (or *Local PC*, so it also works without any saved connection), opens only that one and shows one full-width panel for viewing (`F3`), editing (`F4`), creating directories (`F7`), deleting (`F8`) and opening files locally. Copy and move (`F5`/`F6`) need a second connection and are left out: the key bar shows no label for them, the *File* menu does not offer them, and pressing them shows a short note. The menu bar reads *Panel / File / Options*
- **Changed** file manager: downloading from a server is faster over slow or distant connections. Large files keep up to 4 blocks of 2 MB in flight instead of pausing after every block, as uploads already did since Build 81; small files still need only one read request. Measured on a 40 Mbit/s link with 40 ms ping: one large file 35.7 → 38.8 Mbit/s (120 ms ping: 29.6 → 37.2), 500 small files unchanged
- **Added** file manager: temporary files `.ssh-easy-copy-….tmp` left behind by an interrupted copy (e.g. after a lost connection) are removed the next time you copy into the same existing folder. Only files with exactly this name pattern that are regular files, unchanged for at least 24 hours and – on servers – private (mode 0600) are removed, at the end of the copy and only if they did not change in the meantime; at most 100 per copy. Every removal is written to the log
- **Security** file manager: when moving between two connection entries that point to the same server, the check file that detects "source and target are the same folder" now has its own name (`.ssh-easy-probe-….tmp`) and fails closed: if it disappears during the check, nothing is moved (message "could not verify whether source and target are the same folder"). Before, a vanished check file counted as "different folders", and moving could delete the only copy (finding of the security audit of this build before release)

## [v0.81] – Build 81
- **Changed** file manager: copying over slow or distant connections (internet) is much faster. Large files keep up to 4 blocks of 2 MB in flight instead of pausing after every block, up to 32 files are transferred at the same time (was 8), permissions and modification time are set in one round trip, and new directories are created in parallel (each one still becomes private before anything is created inside it). Measured on a 40 Mbit/s link with 40 ms ping: 4 KB files 0.9 → 4.0 Mbit/s, 100 KB files 15.8 → 31.4 Mbit/s, one large file 34.5 → 37.9 Mbit/s, directories about 6× faster
- **Fixed** file manager: a copy over a connection that died silently (Wi-Fi change, router restart, NAT timeout) hung forever, and `Esc` could not stop it. File manager connections now send a keepalive every 15 s; if the server neither answers it nor sends anything else for 45 s, the connection is closed (slow but working links are not cut) and the copy ends with the message "connection lost". A partly written temporary file `.ssh-easy-copy-….tmp` can remain on the target in this case, because nothing can be deleted over a dead connection

## [v0.80] – Build 80
- **Changed** file manager: *Options → Extensions for F9* is now a sorted, scrollable list with a visible cursor instead of one long text field. `Del` removes the extension under the cursor after a yes/no question (`j`/`y` confirms, `Enter` does not), `Tab` or `Ins` jump to the *New extension* field, `Enter` adds the extension and sorts it in. Only lowercase letters `a`–`z` and digits `0`–`9` can be typed (capital letters become lowercase). Extensions outside the safe default list still need the strong security warning. Every change is saved immediately; an empty list now stays empty (F9 opens nothing) instead of falling back to the default list

## [v0.79] – Build 79
- **Security** file manager: when copying or moving several entries at once, names that a Windows target treats as the same file (`a.txt.` and `a.txt`, or case variants beyond plain ASCII such as the Kelvin sign) are now checked one by one. Before, the second file could silently replace the first, and moving could lose both sources (finding of the automated security review of Build 78)

## [v0.78] – Build 78
- **Changed** file manager: copying and moving many small files is much faster. Up to 8 files are transferred at the same time, directory listings replace one server round trip per file (on both sides), and each file is read while it is being written (read-ahead limited to 64 MB in total and 16 MB per file). When moving, a source file is still only deleted after it has been completely written and renamed on the target. Every file still goes through an exclusive temporary file and an atomic rename. Names that differ only in upper/lower case (e.g. README and readme copied to Windows) and names a server may reinterpret (trailing dot or space, "~", non-ASCII) are still checked one by one, so nothing is overwritten without asking

## [v0.77] – Build 77
- **Added** file manager: each connection (including *Local PC*) opens in the directory you were in last time. If that directory no longer exists or cannot be read, it starts in the home directory. The paths are stored in the configuration, not in exported connection lists

## [v0.76] – Build 76
- **Fixed** Windows: a horizontal scroll bar could appear at the bottom of the console window (it could not be scrolled, but hid the last line). ssh-easy now shrinks a screen buffer that is wider than the window right away and, for a scroll bar that appears although nothing can be scrolled, briefly re-applies the window width so the console recalculates its frame (at most 3 attempts, 2 s apart). Corrections are written to the log
- **Fixed** file manager: switching to another program with `Alt`+`Tab` no longer marks a file (Windows reports the `Alt` key like `Insert`)

## [v0.75] – Build 75
- **Changed** source file headers now consistently name Kurt Ingwer as author (11 files had a wrong author line); no functional changes

## [v0.74] – Build 74
- **Security** symlinks are no longer created at all when copying or moving from a server to the local PC; they are skipped with a message (and stay on the server when moving). Even a target without `..` could point to existing local files such as `~/.ssh` (finding of the automated security review of Build 73). Copies between servers keep symlinks as before

## [v0.73] – Build 73
- **Added** menus in the file manager like in mc: `F9` opens the menu of the active panel, `←`/`→` switch menus, `↑`/`↓` choose, `Enter` runs, `Esc`/`F9`/`F10`/`q` close. Only what ssh-easy offers is listed: *Left*/*Right* – Rescan (also `Ctrl+R`); *File* – View, Edit, Copy, Move, Make directory, Delete, Invert selection, Exit; *Options* – Appearance and Extensions for F9. mc's *Command* menu is left out because ssh-easy offers none of its entries
- **Added** *Options → Appearance* switches between the classic, ssh-easy and monochrome colour themes; the choice is saved
- **Added** *Options → Extensions for F9* sets which file types `F9` in the viewer opens with the default program (empty = safe default list); the list is saved. Types outside the safe default list (programs, scripts, Office …) are not blocked, but only accepted after a strong security warning confirmed with `j`/`y` (`Enter` does not confirm). Opening such a file with `F9` asks once more ("Really open it locally?")
- **Added** 13 new tests (593 total, all green)

## [v0.72] – Build 72
- **Security** when copying from a server to the PC, symlinks whose target contains `..` are no longer created (another link in the copied tree could turn such a target into a way out of the directory; finding of the automated security review of Build 71)

## [v0.71] – Build 71
- **Security** files copied from a server to the PC are now marked as downloaded before their original permissions are applied, so read-only files are marked too; if marking fails, the file is not placed (drives without alternate data streams such as FAT are exempt) (finding of the automated security review of Build 70)
- **Security** symlinks copied from a server to the PC are only created if they are relative and stay inside the copied directory; links to absolute paths, other drives or outside the directory are refused with a message (finding of the automated security review of Build 70)
- **Added** 6 new tests (580 total, all green)

## [v0.70] – Build 70
- **Added** *Local PC* as a connection in the file manager: it is offered first in the connection choice (left or right, not on both sides) and shows the file system of your computer, starting in your home directory. Copying, moving, creating directories, deleting, viewing and editing work between your PC and a server just like between two servers
- **Added** on Windows `..` above a drive root (e.g. `C:\`) leads to the drive list (`C:`, `D:`, …) to switch drives; copying, moving, creating and deleting are refused in the drive list
- **Security** files copied from a server to the local PC are marked as downloaded (Windows: Mark of the Web, so SmartScreen warns before running them; macOS: quarantine). On Windows names that Windows would not create unchanged (`CON`, `NUL`, `a:b` = alternate data stream, trailing dot or space, `<>:"|?*`) are refused when copying to the PC and in `F7`
- **Changed** the file manager now needs only one connection (the other side can be *Local PC*); without any connection its entry stays greyed out
- **Added** 16 new tests (574 total, all green)

## [v0.69] – Build 69
- **Security** `F8` on servers without `realpath`: the panel directory itself is now compared with its state at the start (type and symlink target) before every removal (finding of the automated security review of Build 68)
- **Added** 1 new test (558 total, all green)

## [v0.68] – Build 68
- **Security** `F8` always checks the directories with `Lstat` again and compares the canonical path (`realpath`) only in addition – a server whose `realpath` does not resolve symlinks can no longer make the check pass by itself (finding of the automated security review of Build 67). The panel directory itself may still be a symlink (e.g. a linked home)
- **Added** 2 new tests (557 total, all green)

## [v0.67] – Build 67
- **Security** `F8` now checks the whole path chain before every removal, not only the parent directory: the canonical path (SFTP `realpath`) of the directory must match the expected one, so a directory replaced anywhere above is detected (finding of the automated security review of Build 66). Panels whose own path goes through a symlink keep working
- **Added** 2 new tests (555 total, all green)

## [v0.66] – Build 66
- **Security** `F8` re-checks the directory chain after reading each directory and the parent directory before every removal; if a directory was replaced by a symlink while deleting, nothing inside it is deleted any more (finding of the automated security review of Build 65)
- **Added** 3 new tests (553 total, all green)

## [v0.65] – Build 65
- **Added** `F6` moves the marked entries (or the entry under the cursor) to the other panel: same dialogs as copying (confirmation, progress, overwrite question). Each file is copied through a temporary file and renamed; only then is the source deleted. Files that failed or were skipped stay in the source (and stay marked), directories are removed only once they are empty
- **Added** `F7` creates a directory in the active panel (`Enter` create, `Esc` cancel; `q` is a normal character there). Names with `/`, `\`, control characters, `.` or `..` are refused; afterwards the cursor stands on the new directory
- **Added** `F8` deletes the marked entries (or the entry under the cursor), directories recursively with their contents. The confirmation must be answered with `j`/`y` – `Enter` does not delete, so an accidental `F8` `Enter` destroys nothing. Symlinks are deleted themselves, never their target; `Esc` cancels while deleting; entries that could not be deleted stay marked
- **Security** moving refuses a target that is the source itself, also when both panels reach the same server through two different connection entries (a short probe file shows whether both directories are the same) – otherwise deleting the source would destroy the only copy. A directory cannot be moved into itself
- **Security** deleting refuses names with `/`, `\` or control characters sent by a server (e.g. `../x`) and limits the number and depth of entries like copying
- **Changed** the compiled binary `src/ssh-easy` is no longer tracked in the repository (now in `.gitignore`)
- **Added** 42 new tests (550 total, all green)

## [v0.64] – Build 64
- **Security** `F9` no longer opens any Office format, including `.docx`, `.xlsx` and `.pptx`: besides embedded macros they can load macro templates from the internet, link external OLE objects or use DDE fields – a reliable check would need a full Office parser (finding of the automated security review of Build 63). Office files can still be viewed with `F3` and copied with `F5`; the content check added in Build 63 was removed again
- **Changed** 508 tests, all green

## [v0.63] – Build 63
- **Security** `F9` no longer opens the legacy Office formats (`.doc`, `.xls`, `.ppt`), RTF and OpenDocument files (`.odt`, `.ods`, `.odp`, `.odg`) – they can carry macros or embedded OLE objects. `.docx`, `.xlsx` and `.pptx` are checked after downloading: they must be a real Office ZIP container without macros (`vbaProject.bin`) or ActiveX controls, otherwise they are not opened and the copy is deleted (Office detects files by content, so a renamed `.docm` or `.doc` would otherwise slip through; finding of the automated security review of Build 62)
- **Added** 2 new tests (509 total, all green)

## [v0.62] – Build 62
- **Added** editor (`F4`) in the file manager, working like mcedit with an F-key bar at the bottom: `F1` help, `F2` save, `F3` mark block (start, end; a third press unmarks), `F4` search and replace (asks per match: `j`/`y` replace, `n` skip, `a` all, `Esc` cancel), `F5` copy block, `F6` move block, `F7` search (`F7` + `Enter` again searches on), `F8` delete block, `F10`/`Esc` quit (asks to save if there are changes), `Ctrl+Y` delete line. Windows line endings (CRLF), a missing final line break and lone carriage returns are kept exactly
- **Added** binary files and files that are not valid UTF-8 open in an editable hex view: hex digits overwrite the byte under the cursor (e.g. `AD` → `AF`), `Tab` switches to the character column, changed bytes are highlighted, the file size never changes. `F7` searches bytes (`ad ff`) or text
- **Added** saving writes a temporary file with owner-only permissions in the same directory and renames it in one step (original permissions are kept, a failed save leaves the file untouched); if the file was changed on the server since it was opened (size or time), ssh-easy asks before overwriting. Files opened through a symlink are saved to the target, the link stays
- **Changed** the German F10 label of viewer and editor is now "Ende" like in the panels (fits at 80 columns)
- **Added** 39 new tests (507 total, all green)

## [v0.61] – Build 61
- **Security** `F9` (open with the default program) now uses an allowlist instead of a blocklist: only known document and media types are opened (images, PDF, text, HTML, Office without macro variants, audio/video, archives). Everything else – programs, scripts, shortcuts and unknown types (e.g. `.py`, `.jnlp`, `.mhtml`, `.theme`, `.webloc`) – is refused (finding of the automated security review of Build 60)
- **Security** long file names are cut first and normalized afterwards, so a shortened name can no longer end in a dot or space that Windows would strip (which could have turned it into a different extension)
- **Security** on macOS the local copy gets the quarantine attribute (Gatekeeper)
- **Added** 1 new test, extended checks (468 total, all green)

## [v0.60] – Build 60
- **Changed** the file manager viewer now works like the mc viewer with an F-key bar at the bottom: `F1` help, `F2` wrap, `F3`/`F10` quit, `F4` hex/text, `F5` go to line (hex: offset, decimal or `0x…`), `F6` search with a regular expression, `F7` search (case-insensitive, `n` searches on, the field is pre-filled with the last term and the first typed character replaces it), `F9` open. The match line is highlighted; in hex view the raw bytes are searched
- **Added** `F9` in the viewer opens the file locally with the default program of this computer (Windows: by file extension, Linux: `xdg-open`, macOS: `open`) – e.g. a `.jpg` in the image viewer, an `.html` in the browser. The file is downloaded into a private temporary folder (`0700`/`0600`) and deleted when ssh-easy exits (leftovers are removed at the next start)
- **Security** `F9` refuses executable and script types (`.exe`, `.bat`, `.cmd`, `.ps1`, `.vbs`, `.js`, `.hta`, `.msi`, `.lnk`, `.url`, `.reg`, `.jar`, `.iso`, `.desktop`, `.sh`, …) – opening them would run them. The local name is made Windows-safe (no `:`/`\`/`<>|?*`, no reserved device names, no trailing dots/spaces – `evil.exe.` would otherwise become `evil.exe`). On Windows the file gets the Mark of the Web, so Office opens it in Protected View and SmartScreen warns
- **Added** 16 new tests (467 total, all green)

## [v0.59] – Build 59
- **Added** viewer (`F3`) in the file manager: shows the file under the cursor full-screen (loaded via SFTP, at most 16 MiB – larger files are cut with a hint). Content from the server is displayed safely: control and invisible format characters become `?`, tabs become spaces, CRLF works. Long lines are wrapped (`F2` toggles wrapping; without wrapping `←`/`→` scroll sideways), binary files (NUL bytes) open as hex view automatically (`F4` toggles hex/text). `↑`/`↓`, `PgUp`/`PgDn`, `Home`/`End` scroll; `q`, `Esc`, `F3` or `F10` close the viewer. `F3` on a directory enters it like `Enter`, symlinks to files show the target file
- **Added** 16 new tests (451 total, all green)

## [v0.58] – Build 58
- **Security** file manager copy writes every file as an exclusively created temporary file in the target directory, restricted to `0600` right away, and renames it to the target name in one step at the end. Private files are therefore never readable by others during the transfer (if the host refuses to restrict permissions, a private file is not copied), a symlink planted at the target between check and write is replaced instead of written through, an existing target stays untouched until the copy is complete, and copying a file onto itself through two connection entries to the same server (name vs. IP) can no longer empty the source. New directories are `0700` while being filled
- **Security** names received from a server containing a backslash (path separator on Windows SFTP servers) or control characters are rejected when copying; every target path is additionally checked to lie inside the target directory
- **Security** invisible Unicode format characters (e.g. right-to-left override U+202E, zero-width space) in file names are shown as `?`, so a name like `invoice<RLO>fdp.exe` cannot pose as `invoiceexe.pdf`
- **Security** sizes reported by a server are added without overflow and the progress bar is computed safely – a malicious server can no longer crash ssh-easy with absurd file sizes; scanning stops after 1,000,000 entries or 128 directory levels (nothing is copied then)
- **Added** 8 new tests (435 total, all green); verified end-to-end against a real SFTP server

## [v0.57] – Build 57
- **Added** copying with `F5` in the file manager: the marked entries of the active panel (without marks: the entry under the cursor) are copied into the current directory of the other panel. Directories are copied recursively with their content, symlinks as symlinks (their target is not followed), permissions and modification time are kept (silently skipped if the host forbids it). The data flows through this computer, the two servers do not need to reach each other; large buffers are written with concurrent SFTP requests
- **Added** dialogs like in mc: confirmation (`Enter` copy, `Esc`/`q` cancel), progress with current file, file and byte counters and a progress bar (`Esc` cancels, a partially written file is removed), and a question when the target already exists, showing size and date of source and target: `j`/`y` overwrite, `n` skip, `a` all, `k` none, `u` all if newer, `g` all if larger, `Esc` cancel. Existing directories are merged. Errors of single entries do not stop the copy and are reported at the end; afterwards the target panel is reloaded and fully copied entries are unmarked
- **Changed** the file manager entry is always shown; with fewer than two connections it is greyed out with the hint to add two connections or one more connection
- **Security** file names received from a server that contain `/` or are `.`/`..` are rejected (no path traversal out of the target directory on the other server); an existing symlink at the target is replaced instead of written through; copying a file onto itself (same host and path) is refused
- **Added** 31 new tests (427 total, all green)

## [v0.56] – Build 56
- **Added** marking in the file manager: `Insert` marks/unmarks the entry under the cursor and moves down one line (on Windows, where Insert arrives as a NUL key, too); `*` inverts the marking of all entries in the active panel, files and directories alike (like in mc). `..` can never be marked
- **Added** marked entries are highlighted (yellow in the classic and ssh-easy themes, white on dark grey in the monochrome theme); the info line of a panel shows the number of marked entries and the total size of the marked files (e.g. `3 marked, 2058 B`). Marks are kept per panel when switching with `Tab` and are cleared when changing the directory (like in mc)
- **Added** 11 new tests (396 total, all green)

## [v0.55] – Build 55
- **Changed** file manager connection choice: the first entry is now the placeholder "(not selected)" and the cursor starts on it. Enter on the placeholder does nothing, so you cannot end up in the file manager by accidentally pressing Enter twice – both connections have to be chosen deliberately (translated into all 41 languages)
- **Changed** a connection can no longer be paired with itself: the connection chosen for the left panel is removed from the list for the right panel
- **Added** 3 new tests, 1 replaced (385 total, all green)

## [v0.54] – Build 54
- **Security** error messages from connection attempts (file manager and normal connect, key deployment/removal) are shown with control characters replaced: SSH/SFTP error texts can contain text sent by the server (e.g. during the handshake) and could otherwise inject terminal escape sequences (finding of the automated security review of Build 53)
- **Added** 2 new tests (383 total, all green)

## [v0.53] – Build 53
- **Added** file manager (first draft of a reduced Midnight Commander clone for copying between two SSH hosts): new last entry in the connection list, separated by a blank line. Choose the left and the right connection one after the other (`q` goes back at any time); both are opened as separate SSH connections without tunnels, independent of connections already open in the list (agent/keys, password prompt if needed, known_hosts check as usual). Files are listed via SFTP, nothing has to be installed on the servers
- **Added** two-panel view: turquoise menu bar at the top, F-key bar at the bottom, no command line. Each panel shows `user@host:path`, name, size and modification time; directories first, `..` on top, start directory is the user's home. `Enter` changes into a directory or `..` (cursor lands on the directory you came from), `Tab` switches panels, arrows/PgUp/PgDn/Home/End move the cursor, `F10` or `q` closes both connections and returns to the list with the file manager entry still selected
- **Added** a directory without permission keeps the panel in the current directory and shows a message; symlinks to directories are marked with `~` and are not followed (message instead)
- **Added** three colour themes prepared (classic mc, ssh-easy, monochrome); switching via the Options menu follows in a later build. Menu and F1–F9 are visual only in this draft
- **Security** file names from the server are shown with control characters replaced (no terminal escape injection via crafted file names)
- **Fixed** after deleting the last connection the cursor stays on a connection instead of jumping to the file manager entry
- **Added** 43 new tests (381 total, all green)

## [v0.50] – Build 50
- **Changed** the status view no longer shows an empty "Tunnel:" heading for connections without (enabled) tunnels; it shows "No tunnels" instead (translated into all 41 languages)
- **Added** 1 new test (280 total, all green)

## [v0.49] – Build 49
- **Security** DNS fallback hardening (automated security review of Build 48): local-only names (no dot, `.local`, `.lan`, `.internal`, `.home.arpa`, `.fritz.box`, …) are never sent to public DNS servers. If an address came from the public fallback DNS and the host key is still unknown, it is no longer trusted automatically (no trust-on-first-use) — ssh-easy explains that you should connect once via the local network or by IP. Known hosts are unaffected and still protected by known_hosts
- **Security** Windows auto-update via setup: every setup is downloaded into its own freshly created, owner-only subfolder; right before the elevated start ssh-easy verifies that nothing but the setup is in that folder (protection against DLL planting next to an elevated installer)
- **Added** 9 new tests (279 total, all green)

## [v0.48] – Build 48
- **Added** connection groups: a colon in the name is a group separator (`Office:Server1`, `Office:NAS` → expandable group *Office*). Only the first colon splits; names need text before and after the colon. A group shows a green dot when any member is connected
- **Added** scrollable connection list: at most 15 rows are visible (fewer in small windows), `↑ +N` / `↓ +N` show hidden rows; PgUp/PgDn/Home/End page through long lists
- **Added** optional auto-update from GitHub releases (toggle with `u`, last menu line, off by default): download at startup, installation on exit. Linux replaces the binary atomically; Windows renames the running EXE (`.old`, removed on next start) or, when installed in *Program Files*, runs the setup silently with UAC elevation. Mandatory SHA-256 check against the GitHub API digest, size and format check, downloads only from this repository's release URL. Before installing, the checksum is verified again; on Windows the setup is hashed through a handle that blocks writes, deletes and renames until it has been launched (no swap window before the elevated start). The download folder must not be a symlink/reparse point, planted symlinks at the target path are not followed
- **Added** DNS fallback: if the system DNS does not work (timeout, server error), names are resolved via 1.1.1.1, 1.0.0.1, 8.8.8.8 and 8.8.4.4, starting with the server that worked last (rotation). An unknown name (NXDOMAIN) is not sent to public servers. IPv4 addresses are tried before IPv6
- **Added** the window size (columns × rows) is remembered and restored on Windows unless the window was maximized, fullscreen or minimized (checked every 2 s, after resizing and on exit; skipped in Windows Terminal, which remembers its own size)
- **Added** the password prompt shows host and, on the next line, the user name
- **Changed** first connection attempt uses a 5-second connect timeout; a network error (host off, DNS failure, handshake timeout) stops immediately instead of trying every SSH key with its own 10-second timeout. Without any SSH key or agent, the host is probed first, so an unreachable host is reported right away instead of asking for a password
- **Changed** the list shows at most two tunnel ports, further ports as a count (`+3 more`)
- **Changed** tunnels that could not be opened are shown in red (list and status view) without the error text; details remain in the log. If a hidden port (3rd and later) failed, the `+N more` hint is red
- **Changed** a newly created or renamed connection is selected after saving (its group is expanded)
- **Changed** all UI texts are now translated into all 41 languages (previously several messages, e.g. "This name is already in use", were English in every language); a new completeness test fails the build if a text is missing, a placeholder differs or a sentence is an English copy
- **Fixed** the first key press after leaving the SSH terminal was swallowed (e.g. the first `x` to disconnect did nothing): the stdin forwarder stayed blocked in a read after the session ended and consumed the next key. Input is now cancellable (Unix: cancelreader/epoll, Windows: console input peek) and the forwarder is stopped before Bubbletea takes over stdin again
- **Fixed** the selected row of a connected host only highlighted the green dot, the name stayed on a black background (the dot's reset sequence ended the selection style). Rows are now rendered segment by segment with the same base style
- **Fixed** Shift+Insert did nothing in the connection form and password prompt on Windows: Bubbletea v1 does not map VK_INSERT and delivers a NUL rune; ssh-easy now checks that Shift and Insert are really pressed (GetAsyncKeyState) — Shift+Ctrl or Alt+Shift (layout switch) do not paste. Plain Insert no longer inserts a NUL character. `ESC[2;2~` from Unix terminals pastes as well
- **Added** 115 new tests (270 total, all green)

## [v0.47] – Build 47
- **Security** Shift+Insert paste into the SSH session now supports bracketed paste. ssh-easy watches the session output for `ESC[?2004h` / `ESC[?2004l` (also combined, e.g. `ESC[?1049;2004h`, and split across SSH packets). While the mode is active, pasted text is wrapped in `ESC[200~ … ESC[201~` and embedded start/end markers are stripped repeatedly. Previously a multi-line clipboard (e.g. copied from a crafted web page) was executed line by line in the remote shell. Without the mode the old behavior is unchanged
- **Added** 19 new tests in `bracketed_paste_test.go` (155 total, all green)

## [v0.46] – Build 46
- **Fixed** the main menu showed "ssh-easy vdev" in installed versions: the build number was read at runtime from `build.txt` next to the executable, which installers don't ship. `build.txt` is now embedded into the binary via `go:embed`
- **Changed** menu title now shows version and build, matching the release scheme: `ssh-easy v0.46 (Build 46)`
- **Added** 5 new tests in `build_info_test.go` (136 total, all green)

## [v0.45] – Build 45
- **Security** OSC 52 clipboard content from the remote host is sanitized: all control characters except tab, CR and LF are removed (C0, DEL, C1). Prevents paste-jacking, e.g. a malicious server planting `ESC[201~` (end of bracketed paste) so that text pasted later into a local shell would execute immediately. Found by automated security review of Build 44
- **Added** 4 new tests (131 total, all green)

## [v0.44] – Build 44
- **Fixed** copying from programs running on the remote host did nothing (e.g. the login link in Claude Code): such programs copy via the OSC 52 escape sequence, which the Windows console (conhost) silently discards. ssh-easy now filters OSC 52 out of the SSH output stream itself and writes the decoded text to the local clipboard (Windows, Linux with xclip/xsel/wl-clipboard). Supports BEL and ST terminators, sequences split across SSH packets, unpadded base64 and all selection parameters. If the clipboard is unavailable, the original sequence is passed through to the terminal emulator
- **Security** OSC 52 is write-only: clipboard read requests (`?`) are never answered, payloads are limited to 1 MiB
- **Security** `golang.org/x/crypto` 0.48.0 → 0.58.0 — closes the reachable critical CVEs in known_hosts handling and the SSH agent path (CVE-2026-42508, CVE-2026-39830 to -39834, CVE-2026-46595, CVE-2026-46597, CVE-2026-39829 and later advisories up to 0.56.0). Also `x/sys` 0.49.0, `x/term` 0.47.0, `x/text` 0.43.0
- **Security** built with Go 1.27.2 (was 1.26.0) — fixes three reachable standard library vulnerabilities (GO-2026-5972 encoding/asn1, GO-2026-4971 net, GO-2026-4602 os). govulncheck: 0 reachable vulnerabilities
- **Added** 26 new tests in `osc52_test.go`

## [v0.43] – Build 43
- **Fixed** font size keys not working on Windows: Bubbletea v1.x drops the Ctrl modifier for character keys in its Windows coninput path (Ctrl+Plus arrives as rune 0x00 — a "ctrl++" key message can never be produced). Font size is now bound to **Ctrl+Up / Ctrl+Down**, which are explicitly mapped as KeyCtrlUp/KeyCtrlDown in Bubbletea's Windows VK table and arrive reliably. The Ctrl+Plus/Minus aliases remain for terminals that can deliver them
- **Added** font size is persisted on exit: the native conhost Ctrl+MouseWheel zoom bypasses the application, so ssh-easy now reads the actual console font size at shutdown and saves it to `font_size` — your mouse zoom survives a restart

## [v0.42] – Build 42
- **Added** clipboard paste in all TUI form fields via Ctrl+V or Shift+Insert (connection form, password prompt, keygen form) — e.g. to paste a password from a password manager. Only the first line of the clipboard is inserted so stray newlines can't trigger an accidental submit
- **Added** console window receives keyboard focus on startup (Windows): `SetForegroundWindow` + `ShowWindow` after `AllocConsole` — no more clicking into the window before you can type
- **Added** Alt+F4 quits the app everywhere (like PuTTY): as a global key in all menu views, and inside a running SSH session via the stdin forwarder detecting the `CSI 1;3S` VT sequence — the session is closed, all connections disconnected and the program exits cleanly
- **Added** PuTTY-style scrollback snap (Windows): typing while scrolled up in the console buffer jumps the viewport back to the input line (`SetConsoleWindowInfo` on each stdin chunk)
- **Added** console font size adjustable via Ctrl+Plus / Ctrl+Minus (Windows, 8–72px via `SetCurrentConsoleFontEx`); the value is persisted as `font_size` in connections.json and re-applied on startup. On Linux a hint points to the terminal emulator's own settings
- **Added** 18 new tests in `feature_ux_test.go` (total: 74 → 92, all green)

## [v0.41] – Build 41
- **Security** Password in `ManagedConnection` now stored as `[]byte` with active zero-out on disconnect (was `string`, immutable and never cleared). New `clearPassword()` helper overwrites the backing array before nulling the reference, reducing RAM lifetime of credentials (HIGH finding)
- **Security** Keyboard-Interactive callback no longer copies the password into an extra `pwCopy` variable – closure references the caller's string directly (one less copy in memory, HIGH finding)
- **Security** `expandTilde()` blocks path traversal: `~/../../etc/passwd` is normalized by `filepath.Join` and would have escaped the home directory. New guard returns the original path when the expanded result is not a prefix of `$HOME` (MEDIUM finding)
- **Security** SSH key auto-discovery in `~/.ssh/` rejects symlinks via `entry.Type().IsRegular()` – a crafted symlink `id_fake → /etc/shadow` no longer triggers a file read (MEDIUM finding)
- **Security** Auto-discovery uses a PEM content whitelist instead of a filename blacklist: new `looksLikePEMKey()` reads the first 11 bytes and only accepts files starting with `-----BEGIN ` (MEDIUM finding). Replaces incomplete skip-list (`known_hosts`, `config`, `authorized_keys`, `known_hosts.old`, `environment`) that let other non-key files through
- **Security** `HostKeyChangedError` is now a typed error with `Hostname` field – detection uses `errors.As()` instead of fragile string matching on the German-localized error message. Transparent through `fmt.Errorf("%w", ...)` wrapping (MEDIUM finding)
- **Security** Windows DACL hardening via `golang.org/x/sys/windows`: new `restrictFilePermissions()` calls `SetNamedSecurityInfo` with an owner-only DACL + `PROTECTED_DACL_SECURITY_INFORMATION` (blocks inheritance) on log file, config, auth-cache, generated private keys and `known_hosts`. Fixes `os.OpenFile(..., 0600)` being a no-op on Windows (MEDIUM finding). CGO-free – uses pure-Go syscalls
- **Added** 12 new tests in `security_fixes_test.go` covering all six hardenings (total: 62 → 74 tests, all green)

## [v0.40] – Build 40
- **Added** Linux/macOS auto-launch in a terminal when started without TTY (e.g. double-click from Nemo/Nautilus/Dolphin): `ensureTerminal()` detects missing TTY + presence of `$DISPLAY` or `$WAYLAND_DISPLAY`, searches for a terminal emulator (respects `$TERMINAL`; falls back through `x-terminal-emulator`, `gnome-terminal`, `konsole`, `xfce4-terminal`, `mate-terminal`, `lxterminal`, `tilix`, `alacritty`, `kitty`, `urxvt`, `rxvt`, `xterm`) and relaunches itself via `exec.Command(emu, "-e", self)`. `SSH_EASY_RELAUNCHED=1` guards against infinite loops. On headless hosts (no display) a clear stderr message is printed instead of retrying
- **Added** `ssh-easy.desktop` + `ssh-easy.png` shipped in `build/` for Linux desktop integration (Exec=ssh-easy, Terminal=true, category Network/ConsoleOnly); can be copied to `~/.local/share/applications/` or the desktop for double-click launch
- **Fixed** build.sh was missing `-ldflags "-H windowsgui"` for Windows targets; would have produced binaries with the wrong taskbar icon if the script was used instead of manual builds

## [v0.39] – Build 39
- **Added** clipboard paste via Shift+Insert inside SSH sessions on Windows: the app now intercepts the `ESC[2;2~` VT sequence, reads the system clipboard and feeds the content into the SSH stdin pipe. CRLF/LF line endings are normalized to CR so pasted multi-line text behaves as if each line was typed followed by Enter. Own stdin forwarder replaces `session.Stdin = os.Stdin` so the interception layer is available without breaking existing passthrough for normal keys and other VT sequences (arrow keys, function keys etc.)

## [v0.38] – Build 38
- **Fixed** double keypress required after leaving SSH terminal with `exit`: `flushStdinBuffer()` was called before the defers (`term.Restore`, `restoreVT`), which can produce console mode-change events after the flush. Moved flush to first-registered defer so it runs last — after all cleanup

## [v0.37] – Build 37
- **Fixed** TUI colors still missing (gray/white) after Build 36: Lipgloss initializes its global renderer at import time — with GUI subsystem there's no console yet, so it caches "Ascii" color profile. Fixed by calling `lipgloss.SetColorProfile(termenv.TrueColor)` immediately after `AllocConsole()`

## [v0.36] – Build 36
- **Fixed** colors missing in main TUI after GUI subsystem switch: `AllocConsole()` creates a console without `ENABLE_VIRTUAL_TERMINAL_PROCESSING` — now enabled immediately after console creation so Lipgloss/Bubbletea can render ANSI colors correctly

## [v0.35] – Build 35
- **Fixed** app icon still showing cmd icon on Windows 11 for non-admin users: switched to GUI subsystem (`-H windowsgui`) + `AllocConsole()` so ssh-easy owns the console window directly — taskbar and title bar now show the correct icon unconditionally

## [v0.34] – Build 34
- **Fixed** app icon not visible in title bar and taskbar for non-admin users: added `SetConsoleIcon` (undocumented kernel32 API) which sets the icon at OS level for the entire console — title bar, taskbar, Alt+Tab

## [v0.33] – Build 33
- **Fixed** app icon not visible in Windows taskbar for non-admin users: added `SetCurrentProcessExplicitAppUserModelID("KurtIngwer.ssh-easy")` so Windows assigns the taskbar button to the app instead of the console host (conhost.exe / Windows Terminal)

## [v0.29] – Build 29
- **Fixed** connection list alignment: selected and unselected entries now share the same indent, eliminating the 2-character offset
- **Removed** red `-` dash for disconnected entries; only connected entries show the green `●`

## [v0.28] – Build 28
- **Fixed** double-keypress required after closing SSH terminal: the trailing `\r` from `exit↵` was left in the kernel tty buffer and consumed by Bubbletea as the first keypress. Fixed by flushing stdin after `session.Wait()` (Unix: `SetNonblock` + drain; Windows: `FlushConsoleInputBuffer`)
- **Changed** status view: ESC no longer disconnects, only `x` does
- **Removed** manual key-gen (`g`) from main list – SSH key is generated automatically on first password login

## [v0.27] – Build 27
- **Changed** connection list now shows only `● Name  [ports]` – host, user and auth type removed (still visible in status view)
- **Added** duplicate name prevention: saving a connection with an already-used name is rejected (case-insensitive; own name excluded when editing)

## [v0.26] – Build 26
- **Added** green `●` indicator for connected entries in the connection list
- **Changed** after a successful connect the app now jumps directly to the status view instead of the list, so `t` for terminal is immediately available

## [v0.25] – Build 25
- **Fixed** auth cache failure counter: network errors (I/O timeout, connection refused, etc.) no longer increment the counter – only genuine SSH authentication rejections do

## [v0.24] – Build 24
- **Added** persistent auth method cache (`~/.ssh-easy/auth-cache.json`): remembers which SSH key or agent worked per connection and tries it first on the next connect
- **Added** `r` key in status view to manually clear the cached auth key for a connection
- After 2 consecutive auth failures the cached entry is deleted and full rediscovery runs

## [v0.23] – Build 23
- **Changed** connection list is now sorted alphabetically by name (case-insensitive)
- **Changed** ESC in status view now disconnects (same as `x`); `q` returns without disconnecting
- Updated help text in all 41 languages

## [v0.22] – Build 22
- **Fixed** Windows taskbar icon: the `.syso` resource files set the Explorer icon but the console host showed its own icon in the taskbar. Fixed by calling `GetConsoleWindow` + `LoadImage` + `SendMessage(WM_SETICON)` at startup via `init()`

## [v0.21] – Build 21
- **Fixed** `removeKnownHost`: hostname is now normalised (lowercase, explicit port stripped) before comparison with `known_hosts` entries

## [v0.20] – Build 20
- **Fixed** host-key change error message: German umlauts (Ä, ü, ö) were garbled due to encoding issue

## [v0.19] – Build 19
- **Changed** all binaries built with `CGO_ENABLED=0` for fully static linking – fixes startup failure on older Linux distributions (e.g. Linux Mint: `CXXABI_1.3.15 not found`)

## [v0.18] – Build 18
- **Fixed** goroutine leak caused by `time.Sleep` in keepalive/reconnect loops; replaced with select-based cancellable waits
- Security improvements

## [v0.17] – Build 17
- **Fixed** language list layout issues
- **Changed** English is now the default language on first start

## [v0.16] – Build 16
- **Added** scrollable language selection window (8 visible entries with arrow navigation)

## [v0.15] – Build 15
- **Added** i18n expanded to 41 languages; language selection list now two-column

## [v0.14] – Build 14
- **Fixed** missing translations for placeholders and tunnel labels

## [v0.13] – Build 13
- **Added** multilingual UI (i18n) with 14 languages and language selection on first start

## [v0.12] – Build 12
- **Fixed** terminal resize: window enlargement is now forwarded to remote programs (mc, vim, …)
- **Fixed** Windows app icon: ICO now uses BMP format instead of PNG
- **Added** Windows installer automatically uninstalls previous version
- **Fixed** ANSI/VT colour rendering in SSH terminal on Windows

## [v0.11] – Build 11 *(Windows hotfix)*
- **Fixed** ANSI/VT escape sequences shown as raw text in Windows SSH terminal

## [v0.10] – Build 10
- **Added** Windows NSIS installer with Start Menu entry and optional desktop icon
- **Fixed** Windows Alt-Tab causing SSH terminal to lose raw mode; terminal resize now works on Windows
- **Added** app icon embedded in Windows executable via `goversioninfo`/`.syso`

## [v0.9] – Build 9
- **Changed** port field now defaults to `22`
- **Changed** Enter key navigates between form fields (no longer requires Tab)

## [v0.8] – Build 8
- **Added** interactive remote terminal session via `t` key (PTY over existing SSH connection)
- **Improved** `known_hosts` cleanup on host-key mismatch

## [v0.7] – Build 7
- **Removed** auth-type and key-path fields from connection form; authentication is fully automatic

## [v0.6] – Build 6
- **Fixed** German umlauts in all UI texts and code comments

## [v0.5] – Build 5
- **Added** host-key-changed warning dialog: alerts the user when a server's host key has changed (possible MITM), with option to accept or abort

## [v0.4] – Build 4
- **Added** automatic SSH key authentication: tries SSH agent and all unencrypted keys from `~/.ssh/` without asking the user
- **Added** auto key-deploy: on first password login a new SSH key is generated and added to `authorized_keys` on the server

## [v0.3] – Build 3 *(initial public release)*
- SSH connection manager with terminal UI (Bubbletea)
- Save, edit, delete connections (stored in `~/.ssh-easy/connections.json`)
- Local port forwarding tunnels per connection
- Password and SSH-key authentication
- `known_hosts` verification (no `InsecureIgnoreHostKey`)
- Tunnels bound to `127.0.0.1` only
- Cross-platform: Linux x64/ARM64, Windows x64/ARM64
