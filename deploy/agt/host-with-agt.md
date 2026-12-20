# Run NovaBase on AGT

AGT is a standalone hosting platform from Nova Inc. The [AGT Android app](https://github.com/kilomene/Agt) supervises native processes. Its public tunnel provides HTTPS ingress. Keep the NovaBase backend on loopback and do not open its HTTP port on the phone or LAN.

## Android ARM64

1. On a trusted build machine with Git, the Go toolchain specified in `go.mod`, and `tar`, check out the reviewed NovaBase commit you intend to deploy. From that checkout, create a bundle in a new output directory:

   ```sh
   sh deploy/agt/install.sh "$HOME/novabase-agt-build"
   ```

   The bundle builds the Android ARM64 executable and includes only the executable and its launcher. There is no data, credential, or updater in the bundle.
2. In AGT, use **New Deployment > Upload Bundle**, choose `novabase-agt-android-arm64.tar.gz`, set the deployment port to `8090`, and set the start command to `sh ./run.sh 8090`. The launcher listens on `127.0.0.1`, not on LAN interfaces. Use the same port in both places. The deployment account must not be root.
3. Keep public access restricted during setup. From a private interactive terminal in that same AGT deployment directory, create the first administrator with a hidden password prompt:

   ```sh
   ./novabase --dir=./pb_data superuser create you@example.com
   ```

   Never put the password in the deployment command or a job payload. NovaBase does not create or print a password on startup. Use the same persistent `pb_data` on restart and set NovaBase's App URL to the intended HTTPS URL when using the gate. Verify `/api/health` and administrative access through the intended HTTPS route before relying on it. Keep `/_/` restricted to intended operators.

For a desktop AGT host, use the binary for the host OS and CPU and set `--http=127.0.0.1:8090` in the supervised start command. Configure the gate to reach that same loopback port from the same host/network namespace. If your AGT version or gate cannot reach a loopback backend, investigate that configuration rather than changing NovaBase to a wildcard listener.

## Existing deployments

Updating source does not change a running deployment. The AGT Android deployment form accepts a start command for a new deployment. Do not assume the UI can edit the command on an existing one.

1. Verify the current data path. With the owner or admin, stop NovaBase writes, turn off any old launcher that would restart it, and take a consistent backup of the full data directory. Keep a verified copy off the device, along with any separately managed configuration or secrets. Do not put data or secrets in the upload bundle.
2. Use an in-place upgrade only if the owner or admin has a supported way to replace the executable and change the existing application's start command. Keep the existing data path and non-root account, and pass that path explicitly, for example `sh ./run.sh 8090 /absolute/path/to/existing/pb_data`. The launcher refuses an explicit path if its `data.db` is missing.
3. Otherwise, ask the owner or admin to stage a separate deployment using a different free port and private access during the restore. Use the same new port in the AGT form and start command. Set an explicit restore path, for example `sh ./run.sh 8091 ./pb_data`, so the new service won't start an empty database. The owner or admin must have a supported way to privately restore the verified backup into this new deployment's own data directory. Do not point both deployments at the same files. If private staging or restore access is unavailable, wait for the AGT owner or admin instead of publishing an empty or unrestored service.
4. Verify the restored data and loopback health. Before cutover, stop writes to the old deployment and restore a fresh final backup if any data changed since staging. Verify the intended HTTPS route and access controls before serving traffic. Keep the old deployment and verified backup for rollback, with its old listener stopped. Deleting a deployment can delete its working directory and data.

AGT's HTTP ingress does not establish reachability for Calls media, TURN or SMTP. See [Calls networking](../../docs/calls.md), [Mail Hooks](../../docs/mail-hooks.md) and [outbound Android DNS](../../docs/android-dns-and-mail.md) separately.
