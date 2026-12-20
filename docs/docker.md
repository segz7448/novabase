# NovaBase in Docker

Use a maintained Docker Engine (28.0 or later) and Docker Compose. [Earlier Docker versions do not reliably isolate localhost publications](https://docs.docker.com/engine/network/port-publishing/). The bundled Compose file publishes HTTP **only to the host's IPv4 loopback**, runs NovaBase as UID/GID `10001:10001`, drops all Linux capabilities, and disables gaining new privileges. It keeps `/pb_data` in the existing `novabase_data` volume.

```sh
./deploy/deploy.sh docker
```

The script checks that `docker version --format '{{.Server.Version}}'` reports 28.0 or later before running Compose. If you start the service with raw `docker compose` or `docker run`, check the server version yourself first. The image builder and runtime use the supported Alpine 3.25 branch.

Studio is at `http://127.0.0.1:8090/_/` on the Docker host. For outside access, put a trusted HTTPS reverse proxy in front on the Docker host or an isolated, trusted container network. Do not publish the NovaBase HTTP port directly, and do not attach untrusted workloads to the app's network. The image listens on the container's interfaces for managed ingress; `EXPOSE` doesn't publish a host port. With `docker run`, use `-p 127.0.0.1:8090:8090`, never `-P` or `-p 8090:8090`. Do not enable host networking or direct routing to the backend. Keep `/_/` restricted to intended operators.

## Build using a trusted module mirror

By default the builder uses Go's normal public module proxy and checksum database. If a restricted runner has a trusted internal mirror of the locked Go dependencies, supply its HTTPS URL to the build without changing the Dockerfile:

```sh
docker build --build-arg GOPROXY=https://go-proxy.example.invalid -t novabase:local .
```

Replace the example URL with your approved mirror. Keep the Go checksum database and the checked-in module checksums enabled; a mirror does not replace integrity verification. Do not put credentials in build arguments.

## Preserve an existing volume when upgrading

Existing volumes or bind mounts might be owned by root. The container does not change their ownership at startup. Before upgrading:

1. In the current Compose project, stop NovaBase, identify the **exact** volume or bind mount currently attached as `/pb_data`, and take and verify a backup of that data. Keep the project name, mount and location unchanged. Do not use `down -v` or create a replacement volume.
2. If necessary, in a separate maintenance step, have the host administrator grant UID/GID `10001:10001` access to the data directory and its SQLite, storage and backup files. For a bind mount, adjust the existing host directory. For a named volume, an offline one-time ownership change can be made with a trusted local image and only the verified volume mounted, for example:

   ```sh
   docker run --rm --network none --user 0:0 \
     --mount type=volume,source=EXACT_EXISTING_VOLUME_NAME,target=/pb_data \
     TRUSTED_LOCAL_IMAGE chown -R 10001:10001 /pb_data
   ```

   Replace both placeholders. Verify the volume name with `docker volume inspect` first: Docker can silently create a new empty volume if the source name is wrong. If using user namespace remapping or rootless Docker, account for the mapped IDs, and verify permissions in your environment. On managed hosts, follow the host's process for existing volumes instead of running this command against them.
3. Rebuild the image for updates; the non-root process does not replace the executable inside the image. Start the rebuilt service with the same volume. Check `/api/health`, confirm that known data is present, and verify the host port mapping with `docker compose -f deploy/docker-compose.yml ps`. A permissions error is a reason to check the mount and ownership, not to run the application as root.

## Managed volumes

Deploy Fly from the NovaBase checkout root using its root `Dockerfile`. The [Fly template](../deploy/fly.toml) sends public HTTP to HTTPS and connects Fly's proxy to the app's port 8090. The image runs NovaBase as UID/GID `10001:10001` on Fly, Render, Koyeb and other container hosts too. A persistent mount replaces the directory prepared in the image; verify that the service account can read and write the actual mounted directory and its existing database, storage and backup files.

Do not use the one-command Fly deploy to upgrade an existing volume before the checks below. Before changing an existing managed deployment, identify the exact mounted volume and verify a backup. Stop NovaBase writes and use the provider's supported maintenance access on that exact mount to adjust permissions if needed. On Fly, [root SSH is for an already started Machine](https://fly.io/docs/flyctl/ssh-console/); arrange maintenance access before deploying the image if an unreadable volume could prevent startup. For Fly mount and snapshot options, see [Fly's volume guide](https://fly.io/docs/volumes/volume-manage/). If you cannot prepare the mount in place, restore to a separate private volume and verify it before any cutover. Do not delete or recreate the old volume to fix permissions, and do not switch NovaBase back to root. A managed hosting deployment has not been verified by the local Docker procedure above.

## Existing cache and log entries

Previously cached protected files or backups and previous proxy or application log entries are not retroactively removed by a code update. Review cache purge, log access and token rotation with your infrastructure owner if the prior configuration stored credentials. Configure proxies to honor `Cache-Control` on downloads and to avoid logging credentials in URL queries.
