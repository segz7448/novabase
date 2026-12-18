# Run NovaBase on AGT

AGT is a standalone hosting platform from Nova Inc. that provides a Linux VM-style environment. It has Windows, Linux and Android versions; the Android version is built on the Linux version. Authorized agents can run operations on AGT, including deploying and restarting workloads and reading logs. This guide covers [AGT for Android](https://github.com/kilomene/Agt), the native app that runs and supervises deployments on your phone in its own Linux environment.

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
