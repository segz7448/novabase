export function inboxAdmin() {
    const field = (label, ex) => t.input({ className: "studio-input", ariaLabel: label, placeholder: ex });
    const collection = field("Auth collection", "users");
    const recipient = field("Recipient record ID", "Exact auth record ID");
    const kind = field("Notification kind", "order.ready");
    const title = field("Notification title", "Your order is ready");
    const body = t.textarea({ className: "studio-input", ariaLabel: "Notification body", rows: 3 });
    const output = t.p({ role: "status" });
    const send = t.button({ type: "submit", className: "btn btn-primary" }, "Publish in-app notification");
    const label = (text, el) => t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, text), el);
    let key = "";
    let previous = "";
    async function publish(e) {
        e.preventDefault();
        const input = {
            collection: collection.value.trim(),
            recipient: recipient.value.trim(),
            kind: kind.value.trim(),
            title: title.value,
            body: body.value,
        };
        if (!input.collection || !input.recipient || !input.kind || !input.title.trim()) {
            output.textContent = "Enter an auth collection, exact recipient ID, kind and title.";
            return;
        }
        if (JSON.stringify(input) !== previous || !key) {
            key = Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, "0")).join("");
            previous = JSON.stringify(input);
        }
        send.disabled = true;
        output.textContent = "Publishing...";
        try {
            const response = await app.pb.send("/api/novabase/inbox/publish", {
                method: "POST",
                body: input,
                headers: { "Idempotency-Key": key },
                requestKey: null,
            });
            output.textContent = `Notification saved: ${response.id}`;
            title.value = "";
            body.value = "";
            previous = "";
            key = "";
        } catch (err) {
            output.textContent = err?.response?.message
                || "Could not confirm delivery. Retry without changing the fields to avoid a duplicate.";
        } finally {
            send.disabled = false;
        }
    }
    return t.section(
        { className: "studio-settings-card" },
        t.h3({}, "App inbox publisher"),
        t.p(
            { className: "txt-hint" },
            "Publish to one app user's private inbox. This does not send email, SMS, or a device push.",
        ),
        t.form(
            { onsubmit: publish },
            label("Auth collection", collection),
            label("Recipient record ID", recipient),
            label("Notification kind", kind),
            label("Notification title", title),
            label("Notification body", body),
            send,
            output,
        ),
    );
}
