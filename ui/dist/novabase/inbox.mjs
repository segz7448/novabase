// Minimal browser SDK. Pass an authenticated NovaBase/PocketBase client.
export function novaBaseInbox(client) {
    const base = "/api/novabase/inbox";
    const send = (path, options = {}) => client.send(base + path, { ...options, requestKey: null });
    return {
        list: ({ limit = 20, cursor = "", unreadOnly = false } = {}) => send("", { query: { limit, cursor, unread: unreadOnly ? "1" : "0" } }),
        setRead: (id, read = true) => send("/" + encodeURIComponent(id), { method: "PATCH", body: { read } }),
        markAllRead: () => send("/read-all", { method: "POST" }),
        // Refresh on initial subscription, subsequent reconnect and invalidation.
        subscribe: async callback => {
            const changed = await client.realtime.subscribe("novabase-inbox", callback);
            try {
                const connect = await client.realtime.subscribe("PB_CONNECT", () => callback({ changed: true }));
                callback({ changed: true });
                return async () => { await Promise.all([changed(), connect()]); };
            } catch (error) {
                await changed();
                throw error;
            }
        },
    };
}
