export function ipFirewall() {
    const status = t.p({ role: "status" }, "Checking firewall settings…");
    const networks = t.dl({});
    app.pb.send("/api/ip-firewall/admin", { requestKey: null }).then((policy) => {
        status.textContent = policy.enabled ? "API and Studio firewall enabled" : "API and Studio firewall disabled";
        for (
            const [label, entries] of [
                ["Allowed networks", policy.allow],
                ["Denied networks", policy.deny],
                ["Trusted forwarding proxies", policy.trustedProxies],
            ]
        ) {
            networks.append(
                t.dt({}, label),
                t.dd({ style: "overflow-wrap:anywhere;" }, entries.join(", ") || "None configured"),
            );
        }
    }).catch(() => {
        status.textContent = "Could not check firewall settings.";
    });
    return t.section(
        { className: "studio-settings-card" },
        t.h3({}, "IP firewall"),
        status,
        t.p(
            { className: "txt-hint" },
            "Controls access to API and Studio routes, including /api/health. Deny wins. Before changing the policy, allow admin and health-probe networks and retain server access for rollback.",
        ),
        networks,
    );
}
