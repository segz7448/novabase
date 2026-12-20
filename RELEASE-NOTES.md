# NovaBase v0.1.6

• Linux setup now requires a pinned release and a trusted checksum. It listens locally by default; use HTTPS for public access.
• The legacy updater is disabled until a signed NovaBase update channel is available.
• MCP requires an explicit collection allowlist and follows record access rules for signed-in users.
• Configured fields are protected at the database boundary. Test upgrade and restore on a private backup using the existing encryption keys.
• Studio keeps credentials in memory, sensitive stored settings are encrypted, and NovaFunctions checks outbound redirects.
• Calls adds NovaBase relay routing, short-lived TURN credentials, and automatic failover. Phone-width scrolling was retested, including Export Collections.

Calls passed local browser tests. Optional end-to-end encryption isn't implemented.
