# Run NovaBase on AGT

[AGT](https://github.com/kilomene/Agt) is a standalone native Android app from Nova Inc. that turns a phone into a Linux hosting server for bots, web servers, APIs, jobs and agent workloads. AGT brings its own Linux environment, deployment supervisor and public HTTP ingress. It is not part of the Termux family and does not run inside Termux. The separate [Termux installer](README.md) does not set up an AGT deployment.

## Example: host a NovaBase API

1. Prepare a NovaBase **Linux** executable that matches the architecture of the AGT Linux runtime. For an ARM64 AGT host, build this from the NovaBase repository on a machine with the Go toolchain listed in `go.mod`:

   ```sh
   GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags nodynamic -o novabase ./examples/base
   ```

2. In AGT use **New Deployment** with the executable in your deployment bundle, choose a port such as `8090`, and keep NovaBase's data in a writable directory that persists across restarts and upgrades. For example, make `novabase` executable in the bundle and use this start command when `8090` is your configured port and `./pb_data` is your persistent directory:

   ```sh
   ./novabase serve --http=0.0.0.0:8090 --dir=./pb_data
   ```

3. Configure your superuser privately before exposing the deployment to the internet. Keep `/_/` restricted to intended operators, set the public HTTPS App URL, check `/api/health` through the intended route and confirm that test records survive an AGT deployment restart. Back up the data off the phone.

AGT's public HTTP ingress can serve the app API, but it does not establish reachability for NovaBase Calls media, TURN or SMTP. For those, check the separate [Calls network setup](../../docs/calls.md) and [Mail Hooks requirements](../../docs/mail-hooks.md). Use the [outbound DNS guide](../../docs/android-dns-and-mail.md) if your AGT Linux environment hides Android resolver detection.
