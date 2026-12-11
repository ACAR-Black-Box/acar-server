# ACAR server

The self-hosted server for ACAR. Phones send it their recordings piece by piece, and it keeps them, so a recording survives the loss of the phone.

## Install

You need Docker with Compose, on amd64 or arm64.

```sh
mkdir acar && cd acar
curl -fsSLO https://raw.githubusercontent.com/ACAR-Black-Box/acar-server/main/compose.yaml
docker compose up -d
curl http://localhost:8080/healthz
```

The server listens on plain HTTP, port 8080, and keeps all its data in a Docker volume mounted at `/data`. Reach it as `http://<ip>:8080`, for example over Tailscale or WireGuard, or put it behind your own HTTPS reverse proxy (Traefik, Nginx Proxy Manager, Synology DSM…).

The server must be served at the root of an address: its own port, or its own subdomain behind your reverse proxy (`https://acar.example.com/`), never a sub-path (`https://example.com/acar/`). Behind an HTTPS reverse proxy, make sure it sends `X-Forwarded-Proto: https` (most do by default): the session cookie is then marked `Secure`.

## First start: create the first Admin

As long as no account exists, the server writes a one-time setup code to its logs, as a warning:

```sh
docker compose logs acar-server | grep "Aucun compte"
```

```
level=WARN msg="Aucun compte. Ouvrez /setup sur ce serveur et saisissez le code 7KQM-X4RT-9WHC."
```

On a NAS, the same line shows in the container's log view. Open `/setup` on the server (for example `http://<ip>:8080/setup`), type the code, choose a username and a password (12 characters at least), and you are logged in as the first Admin. From then on `/setup` no longer exists and no code is logged. A restart before setup makes a new code; older codes stop working.

The web interface is in French. A login lasts as long as you come back at least once a week, for 30 days at most.

## Accounts: Admins and Readers

An account is either an **Admin**, who manages accounts and phones, deletes and restores recordings and reads the audit log, or a **Lecteur** (Reader), who lists, watches and downloads every recording of every phone and manages nothing: the pages it may not use do not exist for it.

To give someone access, open **Comptes** and click **Inviter quelqu'un**: choose the role and say who it is for (a note for you, such as « Pour l'assurance »). The server shows a link, once, with a **Copier** button: hand it over yourself (the server sends no e-mail). It serves once, for 7 days; the person who opens it chooses a username and a password and is logged in. Waiting and expired invitations are listed under **Comptes**, where you can renew one (a new link for 7 more days; the old one stops working) or cancel it. An invitation only stands while the Admin who made it is an Admin: demoting or closing them cancels it.

From the same page, an Admin can:

- switch an account between Lecteur and Admin, effective at its next request;
- **Réinitialiser le mot de passe**: the account's password stops working and its sessions end at once, and a link, shown once and valid 7 days, lets its holder choose a new one;
- **Fermer** (close) an account, after a confirmation page: it can no longer log in, for good, and its username is free again; what it did stays in the audit log.

No one can demote or close the last Admin, nor change their own role or close their own account.

## Pair a phone

In the web interface, open **Appareils** and click **Appairer un téléphone**. Give the phone a name (« Téléphone de Léa »), check the address the phone will use to reach the server, and the server shows a QR code to scan with the ACAR app within 10 minutes. The page says « Appairé » as soon as the phone has scanned it.

The address is the one the phone can reach, which is not always the one your browser uses: your reverse proxy's (`https://acar.example.com`), or the IP and port through your tunnel (`http://100.64.0.7:8080`). It must start with `http://` or `https://` and have no path. The form proposes the address of the last pairing, or else the one your browser used.

Each name must be unique among the paired phones (Devices) that can send. To cut off a lost or stolen phone, click **Révoquer** next to it in the list: from its next request on, it can send nothing more, for good. What it already sent is kept, and it stays in the list, greyed out; its name is free again, to pair the same phone after a reinstall.

A phone can only send recordings: its token gives access to no page of the web interface, and lets it neither list, read, download nor delete anything.

## Watch recordings

Any logged-in account sees the recordings on the home page, newest first, 50 per page: when the phone started filming, which phone, how long, what the server holds (« en cours » until the phone sends the end, then « complet » or « incomplet ») and how it ended (« terminé » or « interrompu »), the Segments missing, and when the last Segment came. Filter by phone, by reception or by period; the filters are in the page's address. The list updates itself every 5 seconds.

Click a recording to watch it in the browser, decrypted on the fly: nothing in clear is ever written to the disk. A recording under way opens live and follows what the phone sends, a few seconds behind. Holes are never hidden: they are listed under the player, and the player jumps over them with a banner. Playback needs nothing from the Internet: its player ([hls.js](https://github.com/video-dev/hls.js), Apache-2.0) is served by the server itself.

A Segment whose file in the data folder no longer matches what the phone sent, or is gone, is shown « altéré » and logged as an error once found (`msg="segment altered"`): look at the disk, or at whoever changed the data folder.

**Télécharger** gives the recording as one MP4 file (`.m4a` for an audio recording), named after its start and its phone (`ACAR 2026-12-11 14-32-05 Téléphone de Léa.mp4`, in the server's `TZ`), which plays in VLC, Firefox, Chrome and the players of Windows and macOS. Holes stay holes, at their place in time; the image keeps its rotation. The file holds what the server has when the download starts, a recording under way included, and is made as it goes, decrypted in memory: nothing in clear is written to the disk.

## Delete a recording: the Trash

An Admin can delete a recording, whatever its state, from its page, after a confirmation. It leaves the list for every account and goes to the **Corbeille** (Trash), where an Admin can still watch, download and restore it, whole: the Segments the phone sends meanwhile are kept. Seven days after the deletion the server purges it for good, by itself (at startup, then every hour): its Segments and everything it knew of it go, but its id, so that a phone sending it again gets `410 recording_deleted` and it never comes back.

Nothing in the interface empties the Trash or purges a recording sooner: a stolen or misused Admin account cannot destroy a recording at once. **The space of a deleted recording only comes back at its purge, 7 days later**: plan the disk for it (the 100 MB margin below can refuse Segments meanwhile).

## Audit log

The **Journal** page, for Admins only, lists who did what in the web interface, the newest first, 50 a page: each opening of a recording's page, each download (and its interruption, if the file was cut short), deletion, restoration and purge, invitations, role changes, password resets (by an Admin or by the Operator with `reset-password`), closures, pairings and revocations. Filter it by account, by action or by recording (the **Historique** link of a recording's page); the filters are in the page's address. Each entry keeps the names of its author and target as they were, so it stays readable after a closure or a purge. Logins are not in it.

Nothing in the interface can change or erase an entry: the database refuses it. This holds against the application, not against whoever holds the machine and its data folder.

## Back up the data folder

The server has one encryption key, made at its first start and kept in the database in the data folder. Phones encrypt what they send with it. **Losing the data folder makes every recording not yet decrypted unreadable for good**, including the Segments still waiting on the phones, and every phone would have to be paired again: back it up. Anyone holding the data folder, or a backup of it, can read the recordings, so keep backups as safe as the server.

Recordings are kept in the data folder too, under `recordings/`, one folder per recording and one file per Segment, still encrypted as the phone sent them: the folder grows with them. A copy of `recordings/` alone, without the database, cannot be read. The server keeps 100 MB free on the disk of the data folder, so that logins and Revocations keep working: below that, it refuses new Segments, which wait on the phones until you make room, and logs an error once (`msg="disk almost full: segments are refused until space is freed"`).

The server logs the key's fingerprint at each start (`msg="server key" fingerprint="…"`), and shows it at the bottom of the **Appareils** page. If it ever changes, the data folder was replaced.

## Lost password

If the only Admin has lost their password, give them a temporary one from the machine, while the server keeps running:

```sh
docker compose exec acar-server /acar-server reset-password admin
```

The command prints a generated temporary password. Every session of that account is logged out, the password must be changed at the next login, and any reset link an Admin made for that account stops working; the audit log records it. An unknown or closed username makes the command fail without changing anything. When an Admin can still log in, a **Réinitialiser le mot de passe** link from the **Comptes** page does the same without the machine.

## Configuration

Environment variables only, set in `compose.yaml`:

| Variable        | Default | Meaning                                                  |
| --------------- | ------- | -------------------------------------------------------- |
| `ACAR_LISTEN`   | `:8080` | Address and port the server listens on, as `host:port`.  |
| `ACAR_DATA_DIR` | `/data` | Folder holding all the server's data (`acar.db` and more). |
| `TZ`            | `UTC`   | Time zone of the dates in the web interface, such as `Europe/Paris`. |

An invalid value stops the server at startup with an error naming the variable (see `docker compose logs`).

The container never runs as root. To keep the data in a host folder instead (common on a NAS), mount it on `/data` (`- ./data:/data`) and set `user:` in `compose.yaml` to the UID:GID owning that folder; both are shown there, commented out.

## Health and version

`GET /healthz` is public. It answers `200` with `{"status":"ok","version":"…","commit":"…"}` when the server and its database respond, and `503` otherwise. Docker uses it to mark the container healthy or unhealthy.

## API for phones

The app talks to the server under `/api/v1/`, in JSON. Errors are a JSON object with a stable code: `{"error": "pairing_invalid"}`.

The pairing QR code holds `acar://pair?v=1&u=<address>&t=<pairing token>&k=<server public key>`: the address to use, a single-use token valid 10 minutes, and the server's HPKE public key (X25519, base64url), which the app must take from the QR code only. The app draws its own upload token, 32 random bytes in base64url without padding, and sends:

```
POST /api/v1/pairing
{"pairing_token": "…", "upload_token": "…", "model": "Pixel 8", "app_version": "1.0.0"}
```

- `201 {"name": "Téléphone de Léa"}`: the phone is paired.
- `200`, same body: the same request was already accepted (same pairing token, same upload token), before the QR code expired. Repeating a request whose answer was lost is safe.
- `400 {"error": "pairing_invalid"}`: the QR code expired, was used by another upload token, or is unknown. Show a new one.
- `400 {"error": "invalid_request"}`: malformed JSON, an upload token that is not 32 bytes, or a model or app version over 100 characters.

Requests of a paired phone carry `Authorization: Bearer <upload token>`. The token never expires; it is refused with `401 {"error": "unauthorized"}` if unknown, and `401 {"error": "device_revoked"}` once the phone was revoked.

### Send a Segment

```
POST /api/v1/segments
Authorization: Bearer <upload token>
Content-Type: application/octet-stream
Content-Digest: sha-256=:<SHA-256 of the body, base64>:

<the Segment file>
```

The body is the whole Segment file, as described in the app's `docs/segment-format.md`; the Recording and the Segment's number are read from its header. The server checks the file arrived whole, opens it with its key, keeps it as received, and answers its Receipt: `{"sha256": "<SHA-256 of the file, lower-case hex>"}`. Only a Receipt lets the phone delete the Segment. Segments may come in any order; a cut upload resumes Segment by Segment.

| Answer | Meaning | The phone… |
| ------ | ------- | ---------- |
| `201` Receipt | Kept. | deletes the Segment. |
| `200` Receipt | This same Segment was already kept (the first Receipt was lost). | deletes the Segment. |
| `413 segment_too_large` | Over 16 MiB. | keeps it. |
| `400 invalid_request` | `Content-Digest` missing, or without a well-formed `sha-256`. | fixes the request. |
| `400 digest_mismatch` | The body is not the file the hash is of: damaged on the way. | sends it again. |
| `400 segment_invalid` | Not a Segment file. | keeps it. |
| `400 unsupported_format` | A Segment format this server does not know: update the server. | keeps it. |
| `422 segment_undecryptable` | Does not open with the server's key. | keeps it. |
| `409 recording_conflict` | The Recording was started by another phone, or in another mode. | keeps it. |
| `409 segment_conflict` | Another Segment is already kept under this number; it stays. | keeps it. |
| `409 segment_beyond_end` | Numbered past the end the phone sent for this Recording. | keeps it. |
| `410 recording_deleted` | The Recording was deleted and purged: the server wants nothing more of it. | stops sending it. |
| `507 storage_full` | The server's disk is almost full. | keeps it and tries later. |

The checks come in that order, after the upload token's; `410` comes as soon as the Recording is known, before any conflict, whatever the phone. A Recording in the Trash, not yet purged, still gets its Receipts. A Segment already kept gets its Receipt even when the disk is full.

### End a Recording

```
PUT /api/v1/recordings/<recording UUID>/end
Authorization: Bearer <upload token>
{"status": "finished", "segments": 12}
```

`status` is `finished` (stopped by the user) or `interrupted` (cut short, found at the app's next launch); `segments` is the number of Segments of the Recording, 0 or more. The end may come before the Segments. It answers the end kept, `201` the first time and `200` when the same end is sent again; `400 invalid_request` for a malformed UUID or body, `409 recording_conflict` for another phone's Recording, and `409 end_conflict` for an end other than the one already kept, or one that leaves out a Segment already kept: the first end stands. For a Recording purged, it answers `410 recording_deleted`, whatever the body.

Every request that passes the upload token, whether accepted or not, updates the phone's **Dernière activité** in the **Appareils** page.

## Updating

```sh
docker compose pull && docker compose up -d
```

Your data stays in the volume; database changes are applied on startup. Image tags: `:latest` (newest release), `:X.Y` or `:X.Y.Z` (pin a release), `:edge` (current `main`, for testing).

## License

[AGPL-3.0](LICENSE).
