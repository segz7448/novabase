# NovaBase v0.1.3

NovaBase v0.1.3 puts the Dashboard first, fixes touch scrolling throughout Studio, and makes the README a practical guide to the control plane and hosting.

## Dashboard and Studio

- Dashboard now opens after sign-in. The main menu runs Dashboard → Collections → Studio → Logs → Settings.
- All 49 Studio pages now scroll with a vertical swipe on phones. Wide tables and the schema diagram still pan horizontally, and API Reference stacks its panels on narrow screens.
- CI checks that touch swipes reach the bottom and scroll back on all 49 pages at 320px and 390px in Light and Dark mode: 196 checks in Chrome mobile emulation.

## README and hosting

- The rebuilt README opens with a looping tour and uses per-section tables with examples and screenshots. It includes hosting guidance for Linux, containers and AGT.
- The AGT guide describes AGT as a standalone hosting platform with a Linux VM-style environment and Windows, Linux and Android versions. The Android version is built on the Linux version.

## Downloads

Download the archive for your platform and verify it against `checksums.txt`. Back up your data before upgrading.

## License

![Nova Inc. animated logo](https://raw.githubusercontent.com/segz7448/NASL/main/assets/nova-inc-logo.svg)

Licensed under the Nova All-purpose Software License (NASL), Version 1.0.

NASL 1.0 applies to NovaBase's original code. The downloads include the original notices for inherited code and third-party components.
