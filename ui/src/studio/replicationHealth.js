export function replicationHealth() {
    const endpoint = "/api/novabase/instance-sync/v1/admin/health";
    const content = t.div({ className: "studio-replication-positions" });
    const status = t.p({ className: "studio-settings-status", role: "status" });
    const refresh = t.button({ type: "button", className: "btn outline", onclick: load }, "Refresh positions");
    const number = new Intl.NumberFormat();
    const n = value => number.format(value);
    const card = (title, value) =>
        t.article(
            { className: "studio-obs-card" },
            t.div({ className: "studio-obs-label" }, title),
            t.div({ className: "studio-obs-value" }, value),
        );

    function render(data) {
        const { local, relay, role } = data;
        const replicas = [...(data.replicas || [])].sort((a, b) => Number(b.holdsHistory) - Number(a.holdsHistory));
        const hub = data.observedLeaderSlot == null
            ? "No hub observed"
            : `Hub observed at slot ${data.observedLeaderSlot}`;
        content.replaceChildren(
            t.h4({}, `This instance: slot ${data.slot} (${role})`),
            t.div(
                { className: "studio-obs-cards" },
                card("Applied position", n(local.appliedPosition)),
                card("Durable position", n(local.durablePosition)),
                card("Queued write windows", n(local.queuedWriteWindows)),
            ),
            relay
                ? t.div(
                    {},
                    t.h4({}, "Group positions"),
                    t.p(
                        { className: "txt-hint" },
                        `${hub}. These are positions known to this voter, not a live connectivity check.`,
                    ),
                    t.div(
                        { className: "studio-obs-cards" },
                        card("Relay head", n(relay.head)),
                        card("Retained frames", n(relay.head - relay.discardedThrough)),
                        card("Discarded through", n(relay.discardedThrough)),
                    ),
                    t.div(
                        { className: "studio-monitor-list" },
                        ...replicas.map(replica =>
                            t.article(
                                { className: "studio-obs-card studio-monitor-card" },
                                t.h4({}, `Slot ${replica.slot} ${replica.voter ? "· Voter" : "· Writer"}`),
                                t.p(
                                    {},
                                    `Confirmed through ${n(replica.confirmedPosition)} · ${
                                        n(replica.framesBehind)
                                    } frames behind`,
                                ),
                                replica.holdsHistory
                                    ? t.p({ className: "txt-hint" }, "Keeps the oldest unconfirmed frames.")
                                    : "",
                            )
                        ),
                    ),
                )
                : t.p(
                    { className: "txt-hint" },
                    "This instance does not vote. Open Studio on a voter to see the group's positions.",
                ),
        );
    }

    async function load() {
        refresh.disabled = true;
        status.textContent = "Loading positions…";
        try {
            const data = await app.pb.send(endpoint, { requestKey: null });
            render(data);
            status.textContent = `Sampled ${
                new Date(data.sampledAt).toLocaleTimeString()
            }. Refresh for current positions.`;
        } catch (error) {
            content.replaceChildren();
            status.textContent = error?.status === 404
                ? "Elected instance replication is not enabled here."
                : "Could not load replication positions. Try refreshing.";
        } finally {
            refresh.disabled = false;
        }
    }

    load();
    return t.div(
        { className: "studio-content studio-replication-health" },
        t.div({ className: "studio-replication-toolbar" }, refresh, status),
        content,
    );
}
