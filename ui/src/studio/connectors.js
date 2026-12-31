import "./connectors.css";

const base = "/api/novabase/connectors";

const providers = [
    {
        id: "postmark",
        title: "Postmark",
        description:
            "Use a Postmark Server API token. The sender in NovaBase Mail settings must be a verified sender or be on a verified domain. Saving supplies credentials; activation switches NovaBase outbound mail to Postmark.",
        fields: [["key", "Server API token", "password"]],
        test: "Run no-delivery test",
        sandbox: true,
        email: true,
    },
    {
        id: "brevo",
        title: "Brevo",
        description:
            "Authenticate your sending domain to keep your own From address. Brevo can rewrite an unauthenticated sender. Inline attachments are not supported by this connector.",
        fields: [["key", "API key", "password"]],
        test: "Run no-delivery test",
        email: true,
    },
    {
        id: "resend",
        title: "Resend",
        description:
            "Verify a sending domain to deliver to anyone. Without one, Resend only delivers from onboarding@resend.dev to your Resend account email.",
        fields: [["key", "API key", "password"]],
        email: true,
    },
    {
        id: "sender",
        title: "Sender (sender.net)",
        description:
            "Transactional email from a verified sending domain. One To recipient per request. Direct SMS sending is not available through this connector.",
        fields: [["key", "API access token", "password"]],
        email: true,
    },
    {
        id: "sendgrid",
        title: "SendGrid",
        description:
            "Use a Mail Send API key and a verified sender. This connector uses the standard SendGrid API region.",
        fields: [["key", "Mail Send API key", "password"]],
        test: "Run no-delivery test",
        email: true,
    },
    {
        id: "twilio",
        title: "Twilio SMS",
        description:
            "Send sign-in codes through Twilio to enrolled phone numbers in one application auth collection. For sandbox only, use Twilio Test Credentials and the magic From number +15005550006. That setting never sends sign-in codes.",
        fields: [["sid", "Account SID", "text"], ["token", "Auth token", "password"], [
            "from",
            "Sending number (E.164)",
            "text",
        ], ["collection", "Auth collection name or ID (not needed for sandbox)", "optional"]],
        test: "Run no-delivery test",
    },
];

export function connectors() {
    const note = t.p({ role: "status" }, "Loading connectors…");
    const cards = t.div({ className: "nb-connector-cards" });
    function send(path, method = "GET", body) {
        return app.pb.send(base + path, { method, body, requestKey: null });
    }
    async function refresh() {
        try {
            const { encryptionReady, configured, activeMail } = await send("");
            note.textContent = encryptionReady
                ? "Credentials are encrypted on the server and are never shown after saving."
                : "Set NB_CONNECTORS_KEY on the server and restart NovaBase before connecting a provider.";
            cards.replaceChildren(...providers.map((item) => card(item, encryptionReady, configured, activeMail)));
        } catch {
            note.textContent = "Could not load connectors. Refresh this page to try again.";
        }
    }
    function card(item, encryptionReady, configured, activeMail) {
        const saved = configured.some((value) => value.id === item.id);
        const active = activeMail === item.id;
        const status = t.p(
            { role: "status" },
            active ? "Active for NovaBase mail" : saved ? "Configured" : "Not configured",
        );
        const operation = t.p({ role: "status", className: "txt-hint" });
        const fields = item.fields.map(([key, label, type]) => {
            const input = t.input({
                type: type === "optional" ? "text" : type,
                required: type !== "optional",
                autocomplete: "off",
                spellcheck: false,
                disabled: !encryptionReady,
            });
            return [key, input, t.label({ className: "nb-connector-field" }, t.span({}, label), input)];
        });
        const save = t.button(
            { type: "submit", className: "btn btn-primary", disabled: !encryptionReady },
            saved ? "Replace settings" : "Connect",
        );
        const sample = item.test
            ? t.button({
                type: "button",
                className: "btn btn-secondary",
                disabled: !item.sandbox && (!saved || !encryptionReady),
            }, item.test)
            : null;
        const activate = item.email
            ? t.button({
                type: "button",
                className: "btn btn-secondary",
                disabled: !active && (!saved || !encryptionReady),
            }, active ? "Restore standard mail" : "Use for NovaBase mail")
            : null;
        const remove = t.button({ type: "button", className: "btn btn-secondary", disabled: !saved }, "Disconnect");
        let pending = false;
        async function action(fn) {
            if (pending) return;
            pending = true;
            operation.textContent = "Working…";
            try {
                await fn();
            } catch (err) {
                operation.textContent = err?.response?.message || "Connector operation failed.";
            } finally {
                pending = false;
            }
        }
        const form = t.form(
            { autocomplete: "off" },
            t.div({ className: "nb-connector-fields" }, ...fields.map((entry) => entry[2])),
            t.div(
                { className: "nb-connector-actions" },
                save,
                ...(sample ? [sample] : []),
                ...(activate ? [activate] : []),
                remove,
            ),
        );
        form.addEventListener("submit", async (event) => {
            event.preventDefault();
            const values = Object.fromEntries(fields.map(([key, input]) => [key, input.value]));
            for (const [, input] of fields) input.value = "";
            await action(async () => {
                await send("/" + item.id, "PUT", values);
                await refresh();
            });
        });
        sample?.addEventListener("click", () => {
            if (!pending) {
                action(async () => {
                    await send("/" + item.id + "/test", "POST");
                    operation.textContent = "Provider accepted the sandbox test. No email was sent.";
                });
            }
        });
        activate?.addEventListener("click", () => {
            if (
                pending || !window.confirm(
                    active
                        ? "Use the standard NovaBase mail settings again?"
                        : "Route NovaBase outbound mail, including reset and verification emails, through " + item.title
                            + "?",
                )
            ) return;
            action(async () => {
                await send("/" + item.id + (active ? "/deactivate" : "/activate"), "POST");
                await refresh();
            });
        });
        remove.addEventListener("click", () => {
            if (!pending && window.confirm("Disconnect " + item.title + " and delete its saved settings?")) {
                action(async () => {
                    await send("/" + item.id, "DELETE");
                    await refresh();
                });
            }
        });
        return t.section(
            { className: "studio-settings-card" },
            t.h3({}, item.title),
            t.p({}, item.description),
            status,
            form,
            operation,
        );
    }
    refresh();
    return t.section({ className: "nb-connectors" }, note, cards);
}
