# NovaBase IPv4 compatibility

This is the standard `net` fallback from `github.com/wlynxg/anet` v0.0.5, with its build constraint removed. The upstream Android-specific implementation links to unexported Go and x/net IPv6 internals. Recent Go toolchains reject those links. Do not disable the linker's linkname checks. NovaBase's WebRTC server instead provides Pion an explicit, already-bound IPv4 interface and does not enumerate Android network interfaces. This shim is not a general replacement for Android or IPv6 interface discovery.
