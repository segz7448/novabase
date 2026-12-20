# Koyeb (free instance)

1. Create a Koyeb account, then **Create Service > GitHub** and pick `segz7448/novabase`.
2. Builder: **Dockerfile** (path `Dockerfile`). Instance: **Free**. Port: **8090**, HTTP.
3. Health check path: `/api/health`.

The free instance has no persistent volume, so treat it as a demo. For data you want to keep, use the [verified Linux installer](../docs/linux-install.md) on a VM.
