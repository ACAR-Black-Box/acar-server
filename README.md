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

## Lost password

If the only Admin has lost their password, give them a temporary one from the machine, while the server keeps running:

```sh
docker compose exec acar-server /acar-server reset-password admin
```

The command prints a generated temporary password. Every session of that account is logged out, and the password must be changed at the next login. An unknown username makes the command fail without changing anything.

## Configuration

Environment variables only, set in `compose.yaml`:

| Variable        | Default | Meaning                                                  |
| --------------- | ------- | -------------------------------------------------------- |
| `ACAR_LISTEN`   | `:8080` | Address and port the server listens on, as `host:port`.  |
| `ACAR_DATA_DIR` | `/data` | Folder holding all the server's data (`acar.db` and more). |

An invalid value stops the server at startup with an error naming the variable (see `docker compose logs`).

The container never runs as root. To keep the data in a host folder instead (common on a NAS), mount it on `/data` (`- ./data:/data`) and set `user:` in `compose.yaml` to the UID:GID owning that folder; both are shown there, commented out.

## Health and version

`GET /healthz` is public. It answers `200` with `{"status":"ok","version":"…","commit":"…"}` when the server and its database respond, and `503` otherwise. Docker uses it to mark the container healthy or unhealthy.

## Updating

```sh
docker compose pull && docker compose up -d
```

Your data stays in the volume; database changes are applied on startup. Image tags: `:latest` (newest release), `:X.Y` or `:X.Y.Z` (pin a release), `:edge` (current `main`, for testing).

## License

[AGPL-3.0](LICENSE).
