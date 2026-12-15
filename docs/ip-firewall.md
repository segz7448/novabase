# IP firewall

NovaBase can restrict requests to the API (`/api`, `/api/*`) and Studio (`/_`, `/_/*`) by IPv4 or IPv6 address and CIDR. Configure the server environment, then restart. With both lists empty, the firewall is off. The policy applies to regular users, superusers, and all API routes, including API health checks and realtime connections. It protects the Studio shell and its static assets, but not unrelated public static files or other custom routes. Use your network firewall for those.

| Setting | Effect |
| :--- | :--- |
| `NOVABASE_IP_ALLOW` | Comma-separated allowed addresses or CIDRs. If set, only matching clients are allowed. |
| `NOVABASE_IP_DENY` | Comma-separated blocked addresses or CIDRs. Deny always wins. |
| `NOVABASE_IP_TRUSTED_PROXIES` | Comma-separated addresses or CIDRs for forwarding proxies you operate. With no proxy configured, the firewall uses the direct socket peer and ignores forwarded headers. |

When configured behind a proxy, restrict trusted addresses to infrastructure you control, make it append the received peer IP to `X-Forwarded-For`, and prevent direct internet access to the backend. NovaBase walks the forwarded chain from the trusted socket peer toward the client. An absent or invalid client address after a trusted proxy is denied. Invalid environment values prevent startup.

**Lockout warning:** there is no health-check or admin exemption. `/api/health` returns 403 to blocked probes even when NovaBase is healthy. Before enabling an allowlist, include your admin and monitoring networks, and retain hosting or shell access outside NovaBase for rollback. Startup logs repeat this warning. Verify both Studio and `/api/health` from the networks that need them. If either is blocked, remove or correct the firewall environment values and restart using your hosting or shell access. Studio → Access → IP firewall displays the active policy to allowed superusers. It does not edit it.
