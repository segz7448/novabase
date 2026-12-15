export function anonymousAuth() {
    const status = t.p({ role: "status" }, "Checking configuration…");
    app.pb.send("/api/anonymous-auth/admin", { requestKey: null }).then((config) => {
        status.textContent = config.enabled
            ? `Enabled for ${config.collection}.`
            : config.collection
            ? `Disabled: ${config.collection} must be an application auth collection with password sign-in and without MFA.`
            : "Disabled. Set NOVABASE_ANONYMOUS_COLLECTION to an application auth collection and restart NovaBase.";
    }).catch(() => {
        status.textContent = "Could not check configuration.";
    });
    return t.section(
        { className: "studio-settings-card" },
        t.h3({}, "Anonymous auth"),
        status,
        t.p(
            { className: "txt-hint" },
            "Guests get an authenticated record. To keep the same record ID and app data, they verify an email address and set a password. Configure NovaBase mail delivery before enabling upgrades.",
        ),
        t.p({}, "Browser client: /_/novabase/anonymous-auth.mjs"),
    );
}
