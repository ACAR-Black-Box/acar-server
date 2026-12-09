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
