import "./connectors.css";
import { connectorPayments } from "./connectorPayments";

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
        test: "Run simulator (uses quota)",
        simulated: true,
    },
    {
        id: "sender",
        title: "Sender (sender.net)",
        description:
            "Transactional email from a verified sending domain. One To recipient per request. Direct SMS sending is not available through this connector.",
        fields: [["key", "API access token", "password"], ["workflowId", "Sender workflow ID (optional)", "optional"]],
        email: true,
        workflow: true,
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
            "Send sign-in codes through Twilio to enrolled phone numbers in one application auth collection. For sandbox only, use Twilio Test Credentials and the magic From number +15005550006. That setting never sends sign-in codes. Twilio's new console can no longer create test credentials; ones made in the legacy console still work.",
        fields: [["sid", "Account SID", "text"], ["token", "Auth token", "password"], [
            "from",
            "Sending number (E.164)",
            "text",
        ], ["collection", "Auth collection name or ID (not needed for sandbox)", "optional"]],
        test: "Run no-delivery test",
    },
    {
        id: "google-drive",
        title: "Google Drive backup",
        description:
            "Connect a Google OAuth client of type TVs and Limited Input devices. After you approve access, new NovaBase backups are copied to your Drive as private files alongside your existing backup storage.",
        fields: [["clientId", "Google OAuth client ID", "text"], [
            "clientSecret",
            "Google OAuth client secret",
            "password",
        ]],
        drive: true,
    },
    ...[
        ["stripe", "Stripe", "Use a Checkout-enabled secret or restricted key and the endpoint's signing secret."],
        [
            "paystack",
            "Paystack",
            "Use a secret API key. If Paystack issues a webhook signing secret, enter it; otherwise the existing API key validates the legacy webhook format.",
        ],
        [
            "flutterwave",
            "Flutterwave",
            "Use a v3 secret key and your webhook secret hash. Set the same hash in Flutterwave.",
        ],
    ].map(([id, title, description]) => ({
        id,
        title,
        description,
        payment: true,
        fields: [["key", "Secret API key", "password"], [
            "webhookSecret",
            "Webhook secret",
            id === "paystack" ? "optionalPassword" : "password",
        ], ["returnUrl", "HTTPS return URL", "url"]],
    })),
    {
        id: "telegram",
        title: "Telegram alerts",
        description:
            "Start your bot in the intended Telegram chat, then enter the numeric chat ID. Saving checks chat access without sending a message.",
        fields: [["token", "Bot token", "password"], ["chatId", "Chat ID", "text"]],
        test: "Send test message",
        realTest: true,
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
        const workflow = t.div({ className: "nb-connector-fields" });
        const signIn = t.div({ className: "txt-hint" });
        const driveStatus = t.p({ className: "txt-hint" });
        if (item.drive && saved) {
            send("/google-drive/status").then(({ lastCopy }) => {
                const values = Object.fromEntries(lastCopy.map(({ name, value }) => [name, value]));
                driveStatus.textContent = values.drive_copy_status
                    ? "Last Drive copy: " + values.drive_copy_status + " (" + values.drive_copy_name + ", "
                        + values.drive_copy_at + " UTC)."
                    : "No Drive copy recorded yet. Create a backup or wait for your next scheduled backup.";
            }).catch(() => {
                driveStatus.textContent = "Drive copy status is unavailable.";
            });
        }
        const fields = item.fields.map(([key, label, type]) => {
            const input = t.input({
                type: type === "optional" ? "text" : type === "optionalPassword" ? "password" : type,
                required: !type.startsWith("optional"),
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
                if (item.drive) {
                    const start = await send("/google-drive/start", "POST", values);
                    signIn.replaceChildren(
                        t.a(
                            { href: "https://www.google.com/device", target: "_blank", rel: "noopener noreferrer" },
                            "Open Google sign-in",
                        ),
                        t.span({}, " and enter this code: " + start.userCode),
                    );
                    const until = Date.now() + start.expiresIn * 1000;
                    let interval = start.interval;
                    operation.textContent = "Waiting for Google approval…";
                    try {
                        while (Date.now() < until && form.isConnected) {
                            await new Promise((r) => setTimeout(r, interval * 1000));
                            if (!form.isConnected) return;
                            const next = await send("/google-drive/poll", "POST");
                            if (next.state === "connected") {
                                await refresh();
                                return;
                            }
                            interval = next.interval;
                        }
                        if (form.isConnected) operation.textContent = "The code expired. Start again.";
                    } finally {
                        signIn.replaceChildren();
                    }
                    return;
                }
                await send("/" + item.id, "PUT", values);
                await refresh();
            });
        });
        sample?.addEventListener("click", () => {
            if (
                pending || item.realTest && !window.confirm("Send one real test message to the configured chat?")
                || item.simulated && !window.confirm("Run one Resend simulation against your sending quota?")
            ) return;
            {
                action(async () => {
                    await send("/" + item.id + "/test", "POST", item.simulated ? { confirm: true } : undefined);
                    operation.textContent = item.realTest
                        ? "Telegram accepted the test message."
                        : item.simulated
                        ? "Resend accepted the simulation. It used sending quota."
                        : "Provider accepted the sandbox test. No message was delivered.";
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
        if (item.workflow && saved) {
            send("/sender/workflow").then(({ workflowConfigured }) => {
                if (!workflowConfigured) return;
                const email = t.input({ type: "email", required: true });
                const button = t.button({ type: "submit", className: "btn btn-secondary" }, "Start Sender workflow");
                const run = t.form(
                    {},
                    t.label({ className: "nb-connector-field" }, "Opted-in contact email", email),
                    button,
                );
                run.addEventListener("submit", event => {
                    event.preventDefault();
                    if (
                        pending
                        || !window.confirm(
                            "Start the configured workflow for " + email.value
                                + "? It can send real email or SMS and use Sender credits.",
                        )
                    ) return;
                    action(async () => {
                        await send("/sender/workflow", "POST", { email: email.value, confirm: true });
                        run.reset();
                        operation.textContent = "Sender accepted the workflow start.";
                    });
                });
                workflow.replaceChildren(run);
            }).catch(() => {
                workflow.textContent = "Sender workflow status is unavailable.";
            });
        }
        return t.section(
            { className: "studio-settings-card" },
            t.h3({}, item.title),
            t.p({}, item.description),
            status,
            driveStatus,
            form,
            signIn,
            operation,
            workflow,
            ...(item.payment ? [connectorPayments(item, send, saved)] : []),
        );
    }
    refresh();
    return t.section({ className: "nb-connectors" }, note, cards);
}
