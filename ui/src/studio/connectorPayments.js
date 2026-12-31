export function connectorPayments(item, send, saved) {
    const content = t.div({ className: "nb-connectors" });
    if (!saved) return content;
    const state = t.p({ role: "status", className: "txt-hint" }, "Checking payment mode…");
    const result = t.div({ role: "status" });
    const orders = t.div({});
    content.append(state, result, orders);
    const fields = [
        ["orderRef", "Order reference", "text"],
        ["email", "Customer email", "email"],
        ["title", "Checkout title", "text"],
        ["amountMinor", "Amount (minor units)", "number"],
        ["currency", "Currency code", "text"],
    ];
    let mode = "";
    const form = t.form({});
    const inputs = fields.map(([key, label, type]) => {
        const opts = type === "number" ? { min: 1, max: 999999999, step: 1 } : {};
        const input = t.input({ type, required: true, ...opts });
        return [key, input, t.label({ className: "nb-connector-field" }, t.span({}, label), input)];
    });
    const create = t.button(
        { type: "submit", className: "btn btn-secondary", disabled: true },
        "Create hosted checkout",
    );
    form.append(t.div({ className: "nb-connector-fields" }, ...inputs.map(a => a[2])), create);
    content.insertBefore(form, result);

    function link(url, label) {
        return t.a({ href: url, target: "_blank", rel: "noopener noreferrer", className: "link" }, label);
    }
    async function refresh() {
        try {
            const { payments } = await send("/payments");
            orders.replaceChildren(
                ...payments.filter(p => p.provider === item.id).slice(0, 8).map(p => {
                    const row = t.p(
                        {},
                        `${p.orderRef}: ${p.amountMinor} ${p.currency} (minor units), ${p.state}${
                            p.sandbox ? " [test]" : ""
                        }. `,
                    );
                    if (p.checkoutUrl) row.append(link(p.checkoutUrl, "Open checkout"), " ");
                    if (p.state !== "paid") {
                        const verify = t.button({ type: "button", className: "btn btn-secondary" }, "Recheck status");
                        verify.addEventListener("click", async () => {
                            verify.disabled = true;
                            try {
                                await send("/payments/" + encodeURIComponent(p.reference) + "/verify", "POST");
                                await refresh();
                            } catch (e) {
                                state.textContent = e?.response?.message || "Couldn't verify this checkout.";
                            } finally {
                                verify.disabled = false;
                            }
                        });
                        row.append(verify);
                    }
                    return row;
                }),
            );
        } catch {
            orders.textContent = "Payment history is unavailable.";
        }
    }
    send("/" + item.id + "/status").then(info => {
        if (info.mode !== "test" && info.mode !== "live") return;
        mode = info.mode;
        state.textContent = `${
            mode === "test" ? "Test" : "Live"
        } key configured. Webhook URL: ${location.origin}${info.webhookPath}`;
        create.disabled = false;
        refresh();
    }).catch(() => {
        state.textContent = "Could not check the saved payment settings.";
    });
    form.addEventListener("submit", async (event) => {
        event.preventDefault();
        if (!mode || create.disabled) return;
        const body = Object.fromEntries(inputs.map(([key, input]) => [key, input.value]));
        body.currency = body.currency.trim().toUpperCase();
        body.amountMinor = Number(body.amountMinor);
        body.mode = mode;
        if (
            !window.confirm(
                `Create a ${mode} hosted checkout for order ${body.orderRef} for ${body.amountMinor} ${body.currency} minor units? This creates a link and does not charge a card.`,
            )
        ) return;
        create.disabled = true;
        result.textContent = "Creating checkout…";
        try {
            const p = await send("/" + item.id + "/checkout", "POST", body);
            result.replaceChildren(link(p.checkoutUrl, "Open hosted checkout"));
            form.reset();
            await refresh();
        } catch (e) {
            const ref = e?.response?.reference;
            result.textContent = (e?.response?.message || "Couldn't create checkout.")
                + (ref ? " Reference: " + ref : "");
            if (ref) await refresh();
        } finally {
            create.disabled = false;
        }
    });
    return content;
}
