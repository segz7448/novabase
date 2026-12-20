# Install NovaBase on Linux

Run NovaBase as an ordinary, preferably dedicated account. The Linux installer does not run under `sudo`, build code, download Go, start a service, or open a port. It installs a fixed official release under `$HOME/.local/novabase` unless you set `NOVABASE_PREFIX` to a different, new absolute directory. The `data` subdirectory is private to the account.

1. Get a reviewed copy of [`deploy/install.sh`](../deploy/install.sh) from an exact NovaBase source revision you trust. Do not pipe a mutable URL to a shell.
2. Pick an exact release from the [official release repository](https://github.com/segz7448/novabase/releases). Obtain the expected SHA-256 for the exact Linux archive and CPU from a release record you have verified separately. Do not use a digest supplied by an unknown mirror. A checksum downloaded alongside an archive checks integrity against that checksum; it does not prove who published either file. NovaBase does not yet provide a signed update channel.
3. Put the exact tag and trusted digest into `TAG` and `SHA256`, then run:

   ```sh
   sh deploy/install.sh "$TAG" "$SHA256"
   ```

   The installer refuses known legacy releases through `novabase-v0.1.3`, which predate these fixes. If no verified newer release is available, stop. Do not work around the check.

4. Create the first administrator locally, before starting the server. The command prompts twice without echoing or putting the password in shell history or process arguments. A protected secret provider can instead feed a single line to `superuser create --password-stdin EMAIL`; do not pass the password on the command line.

   ```sh
   cd "${NOVABASE_PREFIX:-$HOME/.local/novabase}"
   ./novabase --dir=./data superuser create you@example.com
   ./novabase --dir=./data serve --http=127.0.0.1:8090
   ```

5. Studio is at `http://127.0.0.1:8090/_/` on this machine. To use it from your workstation, use an authenticated SSH tunnel or private access. Do not open port `8090` on a cloud firewall. Public traffic should reach an HTTPS reverse proxy on the same host, forwarding to `127.0.0.1:8090`. Redirect or block public HTTP, restrict Studio and administrative API access to intended operators, and configure NovaBase's public App URL with `https://`. Use a valid certificate and verify `/api/health` over HTTPS before allowing users in. Do not send passwords or tokens over public HTTP.

## Run at boot

If you want a service, configure your supervisor to run under the same dedicated non-root account, with a private data directory and the same loopback-only command. A systemd user unit for the default install path can look like this:

```ini
[Unit]
Description=NovaBase

[Service]
WorkingDirectory=%h/.local/novabase
ExecStart=%h/.local/novabase/novabase --dir=%h/.local/novabase/data serve --http=127.0.0.1:8090
Restart=on-failure
UMask=0077
NoNewPrivileges=yes

[Install]
WantedBy=default.target
```

Create the first administrator before enabling the unit. For a user service that must start without a login session, have the host administrator approve and configure user lingering. Do not run the application as root.

## Update or migrate an existing installation

`novabase update` is disabled. It makes no request and replaces nothing. Back up the database, uploads and configuration and verify the restore procedure. Install a separately verified release into a new directory rather than overwriting a running executable. Stop the old service during cutover, migrate backup/data under the non-root account, and check a loopback-only start and HTTPS ingress before serving traffic again. If the old Linux installer created a system-wide unit or opened a firewall port for direct HTTP, remove the old exposure explicitly; the new installer does not modify an existing service or firewall. A legacy setup link may already exist in old logs. If a legacy instance has no real administrator, initialize one locally using the same data directory before reopening ingress. Creating the real administrator removes the legacy temporary account. Treat previous log access as potential credential exposure; review access and rotate exposed credentials as needed.
