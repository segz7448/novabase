import "@/css/frontend-deploys.css";

export function transports() {
    const status = t.div({ ariaLive: "polite" });
    const button = t.button({ className: "btn transparent", type: "button" }, "Refresh mail status");
    const details = t.div({});
    const format = (entry, value) => t.li({}, t.strong({}, `${entry}: `), String(value ?? "Not available"));
    async function refresh() {
        button.disabled = true;
        details.replaceChildren();
        status.textContent = "Checking mail listener…";
        try {
            const s = await app.pb.send("/api/novabase/mail-hooks/status", { requestKey: null });
            if (!s.enabled) {
                status.textContent = "Mail Hooks is disabled on this server.";
                return;
            }
            status.textContent = s.listen
                ? "Mail Hooks is listening."
                : "Mail Hooks is configured but the listener is not running.";
            details.append(
                t.ul(
                    {},
                    format("Listener", s.listen || "Stopped"),
                    format("STARTTLS", s.requireTLS ? "Required" : s.startTLS ? "Available" : "Off"),
                    format("Pending", s.jobs?.pending),
                    format("Running", s.jobs?.running),
                    format("Completed", s.jobs?.done),
                    format("Failed", s.jobs?.dead),
                    format("Max message size", `${s.maxBytes} bytes`),
                    format("Job limit", s.maxJobs),
                ),
            );
            if (s.routes?.length) {
                details.append(
                    t.h4({}, "Recipient routes"),
                    t.ul({}, ...s.routes.map(r => format(r.recipient, r.function))),
                );
            }
        } catch (err) {
            status.textContent = err?.response?.message || "Could not read mail listener status.";
        } finally {
            button.disabled = false;
        }
    }
    button.onclick = refresh;
    refresh();
    return t.div(
        { className: "studio-frontend" },
        t.div(
            { className: "frontend-card" },
            t.h3({}, "NovaTunnel"),
            t.p(
                {},
                "Run a dedicated HTTPS relay on a server you control. The connector opens outbound connections from your phone or PC to the relay.",
            ),
            t.ol(
                {},
                t.li(
                    {},
                    "Choose a public hostname for the app, separate from Studio. Point its DNS at your relay and use a certificate valid for that hostname.",
                ),
                t.li(
                    {},
                    t.code({}, "novabase tunnel credential"),
                    " makes a connector token and a relay digest. Store the token privately; put only its digest in the relay configuration.",
                ),
                t.li(
                    {},
                    "Run ",
                    t.code({}, "novabase tunnel serve --help"),
                    " on your relay, and ",
                    t.code({}, "novabase tunnel connect --help"),
                    " on your phone or PC. Only point the connector at an app you intend to share.",
                ),
            ),
            t.p(
                { className: "txt-hint" },
                "Relay and connector run separately from Studio. This page does not claim that a relay is running or that a public hostname is reachable.",
            ),
        ),
        t.div(
            { className: "frontend-card" },
            t.h3({}, "Mail Hooks"),
            t.p(
                {},
                "Incoming mail for approved recipients is queued to a NovaFunction. The listener and recipient mapping are configured on the server.",
            ),
            t.p(
                { className: "txt-hint" },
                "Set NOVABASE_MAIL_LISTEN, NOVABASE_MAIL_HOSTNAME and NOVABASE_MAIL_ROUTES to enable. For internet mail, your domain's MX must reach the listener on TCP port 25. Keep incoming email data private.",
            ),
            status,
            details,
            button,
        ),
    );
}
