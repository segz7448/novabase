# NovaBase on Android with Termux

This installer is for **Termux only**. The `deploy/agt/` directory name is historical. [AGT](https://github.com/kilomene/Agt) is a separate native Android app with its own Linux hosting runtime; see the [AGT hosting guide](host-with-agt.md) for that route.

This Termux route runs the NovaBase binary on a phone or tablet without requiring root or Docker.

## One command

Install Termux from F-Droid (the Play Store build is outdated), open it, then run:

```sh
curl -fsSL https://raw.githubusercontent.com/segz7448/novabase/novabase/deploy/agt/install.sh | bash
```

It installs `git` and `golang`, builds NovaBase from source (pure Go, no C compiler), creates a superuser, and prints the admin URL and a generated password.

## Start, stop, keep alive

| Task | Command |
| --- | --- |
| Start as a service | `sv-enable novabase` |
| Stop | `sv down novabase` |
| Run in the foreground | `~/novabase/run.sh` |
| Logs | `$PREFIX/var/log/sv/novabase/current` |
| Update | run the install command again, it pulls and rebuilds |

Android kills background apps. Set Termux battery to Unrestricted, keep the wake lock (the script calls `termux-wake-lock`), and on some phones pin Termux in recents.

## Options

Set before the command: `NB_PORT`, `NB_ADMIN_EMAIL`, `NB_ADMIN_PASSWORD`, `NB_REF` (branch or tag), `NB_DIR`.

## Reach it from outside

On the same Wi-Fi use `http://PHONE_IP:8090/_/`. For the internet without opening ports, use a free Cloudflare Tunnel or Tailscale from Termux. Do not expose port 8090 directly on a phone network.

## Limits

- First build takes several minutes and needs about 1 GB free storage.
- 32-bit Android is not supported.
- Data lives in `~/novabase/pb_data`. Back it up with Settings, Backups (S3 supported).

## Outbound DNS

See [Android DNS and auth email](../../docs/android-dns-and-mail.md) for automatic DNS, manual settings, and migration from a standalone DNS helper.
