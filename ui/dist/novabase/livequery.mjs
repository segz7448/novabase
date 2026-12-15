// Live queries client. Subscribes to a filtered list over the realtime
// connection and keeps it current: create and update events upsert the
// record, delete events remove it (a record leaving the filter arrives as a
// delete). The collection's list rule applies on the server per event.
export function novaBaseLiveQuery(client) {
    const topic = (collection, filter) =>
        "novabase-live/" + collection + (filter ? "?filter=" + encodeURIComponent(filter) : "");

    // subscribeList fetches the current matching list, then keeps it updated
    // from live events. callback receives the full list after every change.
    // Returns an unsubscribe function.
    async function subscribeList(collection, filter, callback, { sort = "-created" } = {}) {
        const page = await client.collection(collection).getList(1, 200, { filter, sort, requestKey: null });
        let items = [...page.items];
        const emit = () => callback([...items]);
        emit();

        const apply = (data) => {
            const rec = data.record;
            const idx = items.findIndex((r) => r.id == rec.id);
            if (data.action == "delete") {
                if (idx >= 0) items.splice(idx, 1);
            } else if (idx >= 0) {
                items[idx] = rec;
            } else {
                items.unshift(rec);
            }
            emit();
        };

        const name = topic(collection, filter);
        const unsubTopic = await client.realtime.subscribe(name, apply);
        // refetch after a reconnect, then re-emit
        const unsubConnect = await client.realtime.subscribe("PB_CONNECT", async () => {
            try {
                const fresh = await client.collection(collection).getList(1, 200, { filter, sort, requestKey: null });
                items = [...fresh.items];
                emit();
            } catch (err) { /* keep the last known list */ }
        });
        return async () => {
            await Promise.all([unsubTopic(), unsubConnect()]);
        };
    }

    return { subscribeList, topic };
}
