# ssh-easy

A simple SSH connection manager with Terminal UI (TUI) for managing and establishing SSH connections with local port forwarding tunnels.

> Also available in: [Deutsch](README.de.md)

## Features

- Save and manage SSH connections (name, host, port, user)
- Automatic authentication: SSH agent, all keys in `~/.ssh/`, password fallback
- Local port forwarding (localhost:port -> remote:port)
- Automatic Ed25519 key per connection after a successful login (no passphrase, see *Automatic SSH key*)
- Automatic reconnect on connection loss (max. 5 attempts)
- SSH keepalive (every 30 seconds)
- Colored TUI with status display
- Copy from remote programs: OSC 52 clipboard sequences (e.g. Claude Code, vim, tmux) are written to the local clipboard — also on the Windows console, which does not support OSC 52 itself. On Linux this needs `xclip`, `xsel` or `wl-clipboard` (see *Terminal session: copying and pasting*)
- Groups: a colon in the name groups connections (`Office:Server1`, `Office:NAS` → group *Office*), groups can be expanded and collapsed
- Scrollable list: more than 15 entries are shown in a scrolling window (`↑ +N` / `↓ +N` show the hidden rows)
- Fast failure for unreachable hosts: 5-second connect timeout, no repeated waiting per SSH key
- DNS fallback: if the network's DNS server fails, names are resolved via 1.1.1.1, 1.0.0.1, 8.8.8.8 and 8.8.4.4 (rotating)
- Optional auto-update from GitHub releases (off by default, toggle with `u`); every release is signed (Ed25519)
- Export the connection list — all connections or a selection, SSH keys are never exported (`E`)
- Import connections from an export file — choose entries, existing names are detected (`I`)
- Remembers the window size (Windows console, unless maximized/fullscreen; Windows Terminal remembers it itself)
- 41 UI languages
- Logging to `~/.ssh-easy/ssh-easy.log`
- Cross-platform: Linux (x86/ARM), Windows (x86/ARM)

## Installation

Pre-compiled binaries are available in the `build/` directory:

| File | Platform |
|------|----------|
| `ssh-easy` | Linux x86_64 |
| `ssh-easy-linux-arm64` | Linux ARM64 |
| `ssh-easy-windows-amd64.exe` | Windows x86_64 |
| `ssh-easy-windows-arm64.exe` | Windows ARM64 |

### Windows

Run the installer `ssh-easy-setup.exe` — it will create a Start Menu entry and optionally a Desktop shortcut.

### Linux

```bash
chmod +x build/ssh-easy
./build/ssh-easy
```

## Usage

Start the program:
```bash
./build/ssh-easy
```

### Key Bindings

| Key | Action |
|-----|--------|
| `m` | Show / hide the menu (key help at the bottom; all keys work while it is hidden) |
| `n` | Add new connection |
| `c` | Copy the selected connection into a new one: name (with `#2`, `#3` … appended; long names are shortened to fit 50 characters), host, port, user and tunnels (target port and on/off state) are taken over, SSH keys are not. The cursor stands at the end of the field |
| `e` | Edit connection |
| `d` | Delete connection |
| `Enter` | Connect / show status |
| `x` | Disconnect |
| `j/k` or arrow keys | Navigate |
| `→` / `Enter` on a group | Expand group |
| `←` | Collapse group (also from a group member) |
| `PgUp` / `PgDn` / `Home` / `End` | Page through long lists |
| `u` | Toggle auto-update (shown in the last menu line) |
| `v` | Toggle *Remember connection* (off by default, shown in the menu; see *Remembered selection*) |
| `E` | Export connections (all or a selection) |
| `I` | Import connections from an export file |
| `Enter` on *File manager* | Open the file manager (last list entry, only shown when at least one connection exists) |
| `Tab` | Next form field |
| `Ctrl+V` / `Shift+Insert` | Paste clipboard into form field and password prompt (also on Windows) |
| `Ctrl+Up` / `Ctrl+Down` | Increase / decrease font size (Windows; Ctrl+MouseWheel works too) |
| `r` | Reset window and font size to the system default (Windows console) and delete the remembered selection (without a controllable console only the selection, with a note); in the status view: remove the SSH key (asks first, `j`/`y` confirms) |
| `Esc` | Back / Cancel |
| `q` / `Ctrl+C` / `Alt+F4` | Quit (Alt+F4 also works inside an SSH session); a downloaded update is installed on every way of quitting, also when the window is closed with X |

### Adding a Connection

1. Press `n`
2. Fill in the fields:
   - **Name**: Display name (e.g. "Webserver")
   - **Host**: IP address or hostname
   - **Port**: SSH port (default: 22)
   - **User**: SSH username
   - **Tunnel ports**: Comma-separated port list (e.g. `3306,8080,5432`)
3. Press `Enter` to save

### Authentication

Authentication is fully automatic — no need to choose a method:

1. **SSH agent** — checked first if a running agent is available
2. **SSH keys** — all keys in `~/.ssh/` are tried automatically
3. **Password** — requested as a fallback if the above fail (never stored)

### Automatic SSH key

After **every** successful login – with a password, through the SSH agent or with another key from `~/.ssh/` – a connection that has no key of its own gets one without asking, in the connection list and in the file manager. Future logins are then passwordless:

- ssh-easy creates a new Ed25519 key `~/.ssh/id_ed25519_<host>_<user>` (`_2`, `_3` … if the name is already used by another connection) and adds it to `~/.ssh/authorized_keys` on the server (no duplicates; permissions 700 for `~/.ssh` and 600 for the file are set).
- **The key has no passphrase.** Anyone who can read the file can log in to the server with it. This also applies when the login that triggered it was made through the SSH agent.
- Every connection gets its own key file. The own key is tried before the SSH agent.
- Connections that are set to the SSH agent or already have a key are left alone.
- **Remembering and pausing:** if you remove the key in the status view (`r`, then `j`/`y`) or if 2 attempts failed, that connection gets no automatic key any more. A login with a typed password tries again and turns the automatic key back on.
- Removing a key deletes it from the server and from this PC – but not while another connection still uses the same key file, and – with the same host and user – not from the server either.
- The settings for this are not part of the export.

### Tunnels

Tunnel ports are specified as a comma-separated list. Each port is set up as a local port forward:

```
localhost:3306 -> remote:3306
localhost:8080 -> remote:8080
```

Tunnels behave like `ssh -L` of OpenSSH:
- If the server closes a connection (for example a web server ends an idle keep-alive connection), ssh-easy passes the close on to the browser or client at once, in both directions. Data still on its way is delivered first.
- Opening a tunnel connection gives up after 10 seconds without a sign of life from the server; while data is flowing the limit grows along with it (at most 60 seconds), because on slow lines opening waits behind running downloads.
- A dead line is detected after at most about 1.5 minutes, usually within 40–70 s (no reply to the keepalive and nothing else received from the server); ssh-easy then reconnects automatically (see Auto-Reconnect). A running download does not trigger a false alarm, and neither does a big upload over a slow line (for example an SQL import in phpMyAdmin): data sent counts as a sign of life.
- Versions before v0.97 did not pass the close on: with web servers that end idle connections (nginx after 75 seconds), single files could stay "pending" in the browser for minutes. Workaround for older versions: `keepalive_timeout 600s;` in nginx.

### Groups

A colon in the connection name is a group separator. `Office:Server1` and `Office:NAS` appear as group **Office** with the entries *Server1* and *NAS*. Only the first colon splits (`Office:Rack:1` → group *Office*, entry *Rack:1*). Text is required before and after the colon. A green dot on a group means at least one member is connected. A newly created connection is selected right away (its group is expanded).

### Tunnel display

The list shows the first two tunnel ports, further ports only as a count: `[Tunnel: 3306,8080 +3 more]`. After connecting, ports whose tunnel could not be opened (e.g. port already in use) are shown in red — in the list and in the status view. Details are in the log file.

### Exporting connections

Press `E` (Shift+E) in the list. All connections are selected at first; groups are expanded:

- `Space` toggles the entry under the cursor — on a group it toggles all members (`[~]` = partly selected)
- `a` selects all / none
- `Tab` switches to the file name field (default: `ssh-easy-export-<date>-<time>.json` in your home folder; relative names and `~` refer to the home folder)
- `Enter` exports, `Esc` cancels

The file has the format of `connections.json`, so it can be used as configuration on another computer. It is written with permissions `0600` and never overwrites an existing file. **SSH keys are not part of the export** — neither the key files nor their path; connections that used a key are exported as password connections (automatic authentication still tries the SSH agent and all keys in `~/.ssh/` first).

### Importing connections

Press `I` (Shift+I) in the list — this also works with an empty list, e.g. on a new computer.

1. Enter the file name (suggested: the newest `ssh-easy-export-*.json` in your home folder) and press `Enter`.
2. The connections of the file are shown with check boxes, like in the export (`Space`, `a`, groups toggle all members). Names that already exist are marked **(exists)** and are *not* selected at first. If you select one, it replaces the existing connection (host, port, user and tunnels come from the file; the local ID and a local SSH key setting are kept). `Enter` imports, `Esc` goes back.

The file is treated as untrusted: at most 1 MiB, every entry is validated (name, host, port, user, tunnels), entries with control characters (e.g. terminal escape sequences) are skipped, duplicate names inside the file are skipped, and key paths are never taken over. Only connections are imported — settings like language or auto-update stay as they are.

### File manager

The last entry of the connection list (only shown when at least one connection exists) opens a reduced
Midnight-Commander-style file manager for working with two SSH hosts side by side – or with one:

1. Choose the connection for the **left** panel, then the one for the **right** panel.
   *Local PC* (first entry on the left) shows the file system of your own computer, so you can copy
   between your PC and a server; on Windows `..` above `C:\` shows the drive list
   (`q` goes back to the list at any time). There is no placeholder: the cursor starts on the
   first entry (or on the remembered choice, see below), so look before pressing `Enter`.
   The left connection is not offered again for the right panel. For the right panel the
   first entry is *(none)*: then only the left connection is opened and the file manager shows
   a **single panel** over the full width. Everything below applies – view (`F3`), edit (`F4`),
   make directory (`F7`), delete (`F8`), open locally, menu (`F9`: *Panel*, *File*, *Options*) –
   except copy and move (`F5`/`F6`), which need a second panel as target; `Tab` does nothing there.
   With exactly one saved connection the right panel is asked anyway, so that copying between
   server and PC (*Local PC*) stays possible.
2. Both connections are opened as separate SSH connections **without tunnels**
   (SSH agent / keys first, password prompt if needed; `Esc` cancels the prompt).
   Nothing needs to be installed on the servers — the file lists come via SFTP.
   Only for collecting a large tree before copying or moving, ssh-easy additionally asks the server
   for the whole tree with one `find` command over the same connection (see *Copying*); without
   `find` or without permission to run commands it falls back to SFTP on its own.
3. Both panels start in the user's home directory.

| Key | Action |
|-----|--------|
| `↑` / `↓` / `PgUp` / `PgDn` / `Home` / `End` | Move the cursor |
| `Enter` | Change into the directory or `..` |
| `Tab` | Switch between left and right panel |
| `Insert` | Mark / unmark the entry under the cursor and move down |
| `*` | Invert the marking of all entries (files and directories) |
| `+` / `-` | Select / deselect a group of files by pattern (e.g. `*.txt`; see *Filter and patterns*) |
| `F3` | View the file under the cursor – viewer keys like in mc: `F1` help, `F2` wrap, `F4` hex/text, `F5` go to, `F6` regex search, `F7` search (`n` next), `F9` open with the default program, `F3`/`F10`/`q`/`Esc` close |
| `F4` | Edit the file under the cursor – editor keys like mcedit: `F2` save, `F3` mark block, `F4` replace, `F5`/`F6`/`F8` copy/move/delete block, `F7` search, `F10`/`Esc` quit, `Ctrl+Y` delete line, `Ctrl+V` / `Shift+Insert` / `Ctrl+Insert` paste from the clipboard (text mode); binary files open as editable hex view |
| `F5` | Copy the marked entries (or the entry under the cursor) to the other panel |
| `F6` | Move the marked entries (or the entry under the cursor) to the other panel |
| `F7` | Create a directory in the active panel |
| `F9` | Open the menu (Left, File, Options, Right) – `←`/`→`/`↑`/`↓`, `Enter`, `Esc`; *Left*/*Right* contain *Filter …* |
| `Ctrl+R` | Rescan the active panel |
| `F8` | Delete the marked entries (or the entry under the cursor), directories with their contents – confirm with `j`/`y` |
| `F10` / `q` | Close both connections and return to the list |

Markers in front of names: `/` directory, `~` symlink to a directory, `@` symlink to a
file, `!` broken symlink. Symlinks to directories are not followed (a message is shown).
If you lack permission for a directory, you stay where you are and get a message.
Marked entries are highlighted; the panel's info line shows their number and the total
size of the marked files. Marks belong to their panel and are cleared when you change
the directory.

**Filter and patterns (Build 93):** `F9` -> *Left* / *Right* -> *Filter …* shows only the files that match a
pattern in that panel. Patterns are shell patterns (`*`, `?`, `[a-c]`), case-insensitive; separate several
with `;` (`*.jpg;*.png`); a pattern without wildcards finds names that contain it (`invoice` finds
`2026-invoice-03.pdf`). Directories and `..` always stay visible. An empty input with `Enter` removes the
filter, `Esc` cancels, and an invalid pattern keeps the dialog open so you can correct it. While a filter
is active the bottom border line of the panel shows `Filter: *.jpg (5/9)` (shown/all entries). The filter
belongs to the panel until the file manager is closed; it is not saved. Hidden entries lose their mark, and
`F3`–`F8` and `*` only ever act on visible entries.
`+` selects and `-` deselects a group by the same kind of pattern (also in the *File* menu). Only **files**
are marked; a pattern that ends in `/` (e.g. `src/`) marks directories only. `..` and hidden entries are
never marked; without a hit the message *No matching entries* appears.

**Free space (Build 93):** the right end of the bottom border line shows the free space of the file system
of the current directory, like mc: `87G/196G (44%)` (free/total and the free share; space available to
normal users, base 1024, rounded down). On servers it needs the SFTP extension `statvfs@openssh.com`
(OpenSSH has it); without it nothing is shown. On the local PC the operating system is asked (Linux and
Windows). It is read after every listing, in the background, and never delays the list. If the filter
display and the free space do not both fit, the filter display wins.

**Automatic re-reading (Build 93):** the panels re-read their directory by themselves, so new, changed
and deleted files appear without `Ctrl+R`. The interval is 10 times the time the last reading needed, at
least 5 s and at most 60 s; if one reading takes longer than 15 s, automatic re-reading stops for that
directory until you re-read it by hand. It pauses while a dialog, menu, viewer or editor is open and
while copying or deleting. It never reconnects and never asks for a password: if the connection is lost,
you get the message once and the panel rests until `Ctrl+R`/`Enter`. The cursor stays on the same file in
the same screen row; if the file is gone, it moves to the next entry in the sort order (or the last one),
and marks stay with their names. The same rule applies to `Ctrl+R` and to the reload after `F4`–`F8`.
Switch it in `F9` -> *Options* -> *Automatically reread* (on by default, saved, not part of the export).

**Copying (`F5`)** copies into the current directory of the other panel – directories
recursively, symlinks as symlinks, with permissions and modification time. After a
confirmation a progress window appears (`Esc` cancels). If a target already exists you
are asked, with size and date of both files: `j`/`y` overwrite, `n` skip, `a` all,
`k` none, `u` all if newer, `g` all if larger, `Esc` cancel. The question does not stop the
copy: conflicts wait in a queue and are asked one after the other while everything else keeps
copying in the background (the progress window shows the number of waiting questions; `a`, `k`,
`u`, `g` also apply to the entries already waiting). By default the data flows through your
computer, so the two servers do not need to reach each other (for the direct route between two
servers see *Direct transfer* below). Every file is written
under a temporary name with owner-only permissions and renamed when complete, so a
private file is never readable by others on the target and an existing file is only
replaced once the new one is complete. If such a temporary file `.ssh-easy-copy-….tmp` is
left behind by an interrupted copy (e.g. a lost connection), ssh-easy removes it the next
time you copy into the same folder, once it has been unchanged for at least 24 hours (on
servers only with mode 0600); every removal is written to the log.

Before copying, ssh-easy collects everything to copy (the window shows *Collecting … N files,
M folders*). For a server as source it first reads the whole tree with **one** `find` command
over a separate channel of the same SSH connection; the start paths are passed through stdin,
never on the command line. The answer is checked field by field, limited in size, entries and
time, and compared with a small sample read via SFTP; on any doubt (no `find -printf`, e.g.
BusyBox, no permission to run commands, a different view of the file system, a hanging
channel) ssh-easy falls back to reading via SFTP, which works with up to 32 requests at the
same time. `Esc` stops collecting at once. If `find` hangs or stalls, it is skipped for that
connection until the end of the session. Measured at about 30 ms latency: 30,000 empty
directories take 0.34 s with `find` and 119 s with the parallel SFTP fallback; before Build 90
the same tree was read strictly one directory after the other, which took far longer still.

While copying, the progress window shows the file that is **currently being transferred** (the most
recently started one that is still running, refreshed at most every 100 ms); until Build 91 it showed the
last file of the list. New directories on a server are created with a single command when a copy
creates 8 or more of them (GNU or uutils `mkdir`, mode 0700), with a fallback per directory.
If `find` fails after a lost connection, it gets one new attempt after reconnecting; after 2 failed
attempts (or 3 network drops) it stays off until the file manager is closed.

**Route display (Build 94):** the progress window of every copy or move shows how the data travels:
*via local* (the data passes through this PC) or *via remote* (server to server, or a copy on the
server itself on the same account). On a partial fallback the display changes, and the result names both parts
(*via remote: N, via local: M*).

**Direct transfer server to server (Build 94):** if both panels show servers, the data does not have to
pass through your PC twice (download from server 1, upload to server 2) – server 1 can send it to server 2
itself, which is much faster when your own connection is slow. For that, `rsync` runs on server 1 and
connects to server 2 over SSH. ssh-easy hands server 1 a **restricted agent** for the time of the transfer:
exactly **one** key (the key file ssh-easy itself used to log in to server 2), usable only for server 2
(bound to its host key, `session-bind`), at most 2 signatures, 2 minutes at most; never your system agent
and never any other key. Passwords and key files are never copied to server 1. Server 1 only gets the
host key of server 2 from your `known_hosts` and checks it strictly.

*Threshold (Build 95):* the direct route between two different accounts is offered only for jobs of **10,000 files or
more, or 1 GiB or more** (both limits inclusive). Smaller jobs run at once over this PC without any window, without a
pre-check, without a command on server 1 and without an agent (the log gets one line "Direktweg nicht angeboten"; the
progress window shows *via local*). Only what could really go direct counts: top-level targets that already exist go over this PC anyway and do not count; entries below such targets, "A"/"a" pairs and pipes or devices do not count either. Symlinks count as files, bytes count regular files only.
For big jobs the notice appears only after the job has been scanned. `q`/`Esc` in the notice cancels the copy; nothing
is copied. If the notice stays open for a long time, the state from the end of the scan is copied: new files are not copied along, vanished ones end as errors; with `F6` nothing is deleted wrongly, as only verified entries are deleted. The same account (see below) always goes direct, without notice, whatever the size.

*Risk (shown before EVERY start that reaches the threshold, nothing is stored):* during the transfer, **root or programs of your own
account on server 1 can log in to server 2 as your user and set up permanent access there** (for example add
their own key to `authorized_keys`). Confirm only if you trust server 1. `j`/`y` = direct, `n` = via this PC,
`q`/`Esc` = cancel; `Enter` does nothing. Until you confirm, server 1 receives no agent at all.

*Requirements:* both panels show Linux servers with command execution; `rsync` 3.1.0 or newer on **both**
servers; OpenSSH 8.9 or newer on server 1 (older versions cannot bind the key to server 2 – then ssh-easy
never uses the direct route); server 2 logged in with a **key file** (not a password, not the system
agent); the host key of server 2 in your `known_hosts`; server 1 must be able to reach server 2; sshd on
server 1 must allow agent forwarding; `Esc` must really be able to stop a command on server 1. The target
path must not contain `*`, `?`, `[` or `\`. If a condition is not met, the copy starts at once the usual
way over this PC and the result names the short reason.
Entries whose target already exists always go over this PC, with the usual questions about overwriting.

*Same account* (same host, port and user, also with two entries): `rsync` copies on the server itself, without SSH
and without an agent, therefore without a risk notice.

*Safety:* server 1 gets a private job folder `~/.ssh-easy-xfer-<random>/` (mode 0700) with the file list, the
`known_hosts` line and its own `ssh_config`; it is deleted at the end, after errors and after `Esc`. The command line is fixed, no file name
is ever part of it. The result is not taken from rsync: afterwards ssh-easy checks the target over its own
SFTP connection (*Verification at target: N of M directories checked*) – every file with the right type and
size, every directory, every symlink. Whatever is missing is copied again over this PC. With `F6` only
verified files are deleted in the source. `Esc` stops rsync; what has already been transferred stays at the
target. During the transfer new directories at the target have mode 0700; the real permissions are set at the end.
ssh-easy creates the top-level target directories itself before rsync starts (exclusively, never adopting an existing one)
and checks them afresh before setting permissions and before `F6` deletes the source: if a folder is no longer yours or
group or others may write into it, the subtree is left untouched and the source is not deleted. The verification also checks
permissions; setuid, setgid and the sticky bit are not carried over, as on the path via this PC.

**Time and permissions (Build 94):** existing target directories now also get the modification time of the
source (time only, never the permissions). If the target refuses to set time or permissions (some NAS
or cloud SFTP servers), the copy still counts as done; the result adds *Time/permissions not applied for N
entries (target refused)* and the log gets at most two lines about it. The progress bar no longer jumps
back after a question about overwriting.

**File names on screen:** characters whose width differs between terminals (emoji with skin tone or
joiners, flags, variation selectors, some Indic vowel signs) are shown as `?` in the panels, dialogs and
log, so that the screen no longer shifts. The real names are untouched for copying, moving and deleting.
Umlauts, accents, CJK and box-drawing characters stay as they are.

**Moving (`F6`)** works like copying; each file is deleted from the source only after
its copy has arrived completely. Whatever failed or was skipped stays in the source and
stays marked. A target that is the source itself (e.g. two connection entries for the
same server) is refused. If both panels use the **same account** (same host, port and user –
also with two different connection entries), moving does not copy: the server renames the
entries in one step, which is done in milliseconds, keeps owner and permissions, and never
replaces an existing target (it is copied as before in that case, and always when the user
differs). A check file in the target folder makes sure that both connections really see the
same file system. The result reads *“name” moved* or *N entries moved*. Afterwards the empty
source directories are removed level by level in parallel (the window shows the progress);
only directories are ever removed in this step, never a file.

**Creating a directory (`F7`)** asks for a single name (no `/` or `\`); `Esc` cancels.

**Deleting (`F8`)** removes directories with all their contents. Answer the question with
`j` or `y` – `Enter` alone does not delete. Symlinks are removed themselves, never their
target. `Esc` stops a running deletion. The directory contents are read in parallel beforehand;
checking and deleting still happen one entry after the other, and the whole directory chain is
checked again when entering every directory.

*Fast deletion on Linux servers (Build 92):* if the server runs Linux with GNU `rm`, deleting is
done by ONE `rm -rf --one-file-system` command over the same connection instead of one SFTP
request per entry – 50,000 files take about 0.1 s instead of minutes. This is only used after a
one-time check per connection that `Esc` can really stop `rm` on that server (servers with
`ForceCommand`, `command=` in `authorized_keys` or OpenSSH older than 7.9 keep the old way), and
after a dry run with a small check file that proves that the command and SFTP see the same files.
The marked top-level entries are checked as before; the window says *Deleting on the server …*
and ends with *Deleted on the server* (no count). Whatever `rm` could not remove (no permission,
mounted file system) is deleted by the old way with the old error messages. Without GNU `rm`
(e.g. BusyBox) nothing changes.

**Lost connection:** if a panel's connection breaks (also when only the SFTP session dies),
the panel reconnects once at the next reading – `Enter` into a directory, `Ctrl+R`, or the
reload after copying, deleting or creating. If the login needs a password, a dialog asks for
it; it is used for this one attempt and never stored. `known_hosts` stays mandatory: a changed
host key only gives a message. Nothing repeats by itself, and an interrupted copy is never
resumed.

**Editing (`F4`)** works like mcedit. Line endings (also Windows CRLF) are kept. Binary
files open in a hex view where hex digits overwrite bytes (`Tab` switches to the
character column); the size never changes. Saving goes through a temporary file that is
renamed at the end, keeps the permissions and asks first if the file was changed on the
server in the meantime.

**Pasting in the editor:** `Ctrl+V`, `Shift+Insert` and `Ctrl+Insert` insert the clipboard at the cursor (text mode only; in the file windows `Ctrl+Insert` still marks). Line endings become LF, control characters except Tab and line break are removed. A paste that would make the file larger than 16 MiB is refused with a message. Input lines (search `F7`, replace `F4`) accept the same keys: only the first line arrives, control characters are dropped, a Tab becomes a space, and the line keeps its length limit; an untouched preset is replaced, as with the first typed character. In the hex view, in help and in yes/no dialogs pasting does nothing (an input line in the hex view does accept it).

**Opening locally (`F9` in the viewer)** downloads the file into a private temporary
folder and hands it to the default program of your computer (image viewer, browser, PDF
reader, …). Only known document and media types are opened (images, PDF, text, HTML,
audio/video, archives); Office documents of any kind, programs, scripts, shortcuts and
unknown types are refused because opening them could run them. On Windows the copy is marked as
downloaded from the internet (Protected View, SmartScreen). The copies are deleted when
ssh-easy exits.

The file manager needs at least one saved connection (the other side
can be *Local PC*); until then its entry is not shown. Files copied from a server to your PC are marked as
downloaded (Windows SmartScreen warns before running them).

**Options (`F9` → Options):** *Appearance* switches between the classic (mc), ssh-easy and
monochrome colour themes. *Extensions for F9* shows a sorted list of the file types `F9` in the
viewer opens locally (initially the safe default list). `↑`/`↓`, `PgUp`/`PgDn`, `Home`/`End`
move through it, `Del` removes an extension after confirmation (`j`/`y`), `Tab` or `Ins` jump
to the *New extension* field – only `a`–`z` and `0`–`9` are allowed, `Enter` adds it. Types
outside the safe list (programs, scripts, Office …) are allowed only after a strong security
warning, and opening such a file asks once more. An empty list means `F9` opens nothing. All
changes are saved immediately.
*Automatically reread* switches the automatic re-reading (see above) on or off; `[x]` means on.

### Terminal session: copying and pasting

In the SSH terminal (key `t` in the status view) programs on the server can copy text to your clipboard with the OSC 52 sequence (Claude Code, vim, tmux, …). ssh-easy writes it to the local clipboard.

- **Windows:** works out of the box.
- **Linux:** needs one of `xclip`, `xsel` (X11) or `wl-clipboard` (`wl-copy`, Wayland), for example `sudo apt install xclip` (on pure Wayland `sudo apt install wl-clipboard`). ssh-easy looks for the tool on **every** copy, so a tool you install while ssh-easy is running works at once, without a restart. Order: `wl-copy` on Wayland, otherwise `xclip`, then `xsel`. The text is handed over through stdin only, with a 2 second limit. If the tool hangs or there is no graphical session, copying is switched off for the rest of that terminal session so that the session never freezes. The log gets one line with the reason, never the copied content.
- **Hint:** if the last copy attempt of a terminal session failed because the tool is missing, the status page shows after the session ends: *Copying from the server needs xclip, xsel or wl-clipboard (sudo apt install xclip)* (on pure Wayland: *… needs wl-clipboard (sudo apt install wl-clipboard)*). Without such a tool, terminals such as GNOME Terminal (Linux Mint) silently drop the sequence; kitty, WezTerm and foot handle it themselves.
- **Without installing anything:** in full-screen programs with mouse mode (Claude Code, vim, tmux, …) the program takes the mouse. Hold **Shift** while marking the text with the mouse, then copy with `Ctrl+Shift+C` (terminal emulator copy).
- **Claude Code tips:** `Ctrl+O`, then `[` moves the conversation into the scrollback of your terminal, where it can be marked normally; `CLAUDE_CODE_DISABLE_MOUSE=1` turns the mouse mode off; `/copy`, then `w` saves the text as a file, which you can fetch with `F5` in the file manager.
- **Pasting** (`Shift+Insert`, form fields, `F4` editor) uses the same tool search. `Ctrl+V` in form fields still uses the library's own detection (tool search only at program start); use `Shift+Insert` there if you installed the tool later.

### Password prompt

If automatic authentication fails, ssh-easy asks for the password and shows the host and — on the line below — the user name, so you know which password is meant.

### Remembered selection

Off by default. The switch `v` *Remember connection* in the menu (`m`) turns it on. Then the connection you last opened with `Enter` and the last choice left/right in the file manager (including *Local PC* and *(none)*) are saved at once and preselected at the next start. Switching it off deletes the remembered values; `r` deletes them too. A connection that has been deleted since is ignored. The values are not part of the export.

### Auto-Update

Off by default. Press `u` in the main menu to switch it on (the setting is shown in the last menu line, shown with `m`, and saved). When on, ssh-easy checks the latest GitHub release at startup and downloads the matching file in the background; as long as no update is waiting it checks again every 6 hours, so a release that appears while ssh-easy is running is found too (nothing is searched while quitting); it is installed when you quit – with `q`, `Ctrl+C`, `Alt+F4` and also when you close the window with the X button, even during an SSH session (Windows classic console and Windows Terminal, Linux terminal window):

- Linux, or Windows with write access to the program folder: the binary is replaced
- Windows installed in *Program Files*: the setup runs silently with administrator rights (Windows asks via UAC); the desktop shortcut is kept

Every release contains a checksum list (`ssh-easy-SHA256SUMS`) signed with Ed25519 (`ssh-easy-SHA256SUMS.sig`). ssh-easy verifies the signature with the public key built into the program and only installs a file whose SHA-256 matches the signed list — so even someone with access to the GitHub account cannot push a manipulated update. Size and file format are checked as well — right after the download and again just before installation. Unsigned releases are rejected. Besides the main key, a second public key (backup key) is built in so that the signing key can be replaced without a reinstallation; a signature from either key is valid. Weak keys (points of small order) are rejected. The Windows executables and installers can additionally be Authenticode-signed by `build.sh` when a certificate is set up (optional; not yet in use).

On Windows, ssh-easy starts a short helper without a window for the installation when you quit; it waits until the program has ended and then starts the checked setup (with the UAC prompt). Limit: when Windows logs off or shuts down, programs get no chance to react – the update is then installed at the next regular quit. Up to Build 90, closing the window with the X button on Windows ended the program at once without installing (only `q` worked); fixed in Build 91.

### Auto-Reconnect

On connection loss, ssh-easy automatically attempts to reconnect (max. 5 attempts, 3 seconds apart).

## Configuration

Connections are stored at:
- Linux: `~/.ssh-easy/connections.json`
- Windows: `%USERPROFILE%\.ssh-easy\connections.json`

Log file:
- `~/.ssh-easy/ssh-easy.log`

The log names the version and process ID at start and end ("ssh-easy v0.91 gestartet (windows/amd64, PID 1234)") and records the result of every update check. On Windows PowerShell 5, `Get-Content` shows the UTF-8 log wrongly ("Ã¼" instead of "ü"). Read it like this:

```powershell
Get-Content $env:USERPROFILE\.ssh-easy\ssh-easy.log -Tail 40 -Encoding UTF8
```

Passwords are **never** stored and must be entered on each connection attempt.

Further settings in `connections.json`: `language`, `font_size`, `window_cols` / `window_rows` (last window size, Windows only) and `auto_update`.

## Security

- Passwords are only held in memory at runtime
- Tunnels bind exclusively to `127.0.0.1`
- Host keys are verified against `~/.ssh/known_hosts` (no InsecureIgnoreHostKey)
- Unknown hosts are added to known_hosts after confirmation
- Changed host keys are rejected with a MITM warning
- Configuration file permissions are set to `0600`
- Atomic config file writes
- OSC 52 clipboard: remote programs may only **write** to the local clipboard (max. 1 MiB); read requests are never answered
- Auto-update: downloads only from this repository's GitHub releases; the SHA-256 must match the Ed25519-signed checksum list of exactly this release (public keys built in – the main key plus a backup key for key rotation; private keys only on the build machine), re-checked before installing, plus size and format check
- Export: no SSH keys or key paths, file permissions `0600`, never overwrites or follows a symlink
- Import: size limit, every entry validated, no control/format characters, key paths from the file are ignored, new IDs
- DNS fallback servers are only used when the network's DNS does not answer and never for local names (`.local`, `.lan`, names without a dot, …); an unknown host key reached via fallback DNS is not trusted automatically
- Shift+Insert paste uses bracketed paste when the remote shell enables it (`ESC[?2004h`): pasted text is wrapped in `ESC[200~ … ESC[201~` and embedded markers are removed, so multi-line clipboard content is not executed line by line
- Direct transfer server to server: server 1 only gets a restricted agent with ONE key, bound to the host key of server 2, at most 2 signatures, only after your confirmation (risk notice before every start); the result is verified by ssh-easy itself over its own SFTP connection (see *Direct transfer*)

## Building from Source

Requirements: Go 1.26+ (release builds use the latest Go version)

```bash
cd src
go build -o ../build/ssh-easy .
```

Cross-compilation:
```bash
GOOS=linux  GOARCH=arm64 go build -o ../build/ssh-easy-linux-arm64 .
GOOS=windows GOARCH=amd64 go build -o ../build/ssh-easy-windows-amd64.exe .
GOOS=windows GOARCH=arm64 go build -o ../build/ssh-easy-windows-arm64.exe .
```

## License

MIT – see the [LICENSE](LICENSE) file. Copyright (c) 2026 Kurt Ingwer.
