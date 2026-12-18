// Realtime events invalidate the authoritative, rule-checked first page. Never
// patch an ordered window with a raw record: membership and rank are server decisions.
export function novaBaseLiveQuery(client) {
    const topic = (collection, filter) =>
        'novabase-live/' + collection + (filter ? '?filter=' + encodeURIComponent(filter) : '');

    async function subscribeList(collection, filter, callback, {sort = '-created', limit = 200, onError} = {}) {
        if (!Number.isInteger(limit) || limit < 1 || limit > 200) throw new RangeError('Limit must be 1 to 200');
        const order = sort.split(',').map(part => part.trim()).filter(Boolean);
        if (!order.some(part => part.replace(/^[-+]/, '') === 'id')) order.push('id');
        const name = topic(collection, filter) + (filter ? "&" : "?") + "invalidate=1";
        let closed = false, dirty = false, running = false, timer, catchup, initialized = false;
        let previous = [];
        const token = client.authStore?.token;
        let unsubTopic, unsubConnect, unsubAuth;
        const authorized = () => client.authStore?.token === token;
        const abort = new AbortController();
        async function close() {
            if (closed) return;
            closed = true;
            abort.abort();
            clearTimeout(timer);
            clearInterval(catchup);
            globalThis.removeEventListener?.('online', refresh);
            unsubAuth?.();
            await Promise.allSettled([unsubTopic?.(), unsubConnect?.()]);
        }
        async function read() {
            if (closed || running) return;
            running = true;
            dirty = false;
            try {
                const page = await client.collection(collection).getList(1, limit, {
                    filter, sort: order.join(','), skipTotal: true, requestKey: null, cache: 'no-store', signal: abort.signal,
                });
                if (closed || !authorized()) return;
                const items = page.items;
                const old = new Map(previous.map((record, i) => [record.id, {record, i}]));
                const ids = new Set(items.map(record => record.id));
                const changes = previous.flatMap((record, from) => ids.has(record.id) ? [] : [{type: 'remove', id: record.id, from}]);
                items.forEach((record, to) => {
                    const before = old.get(record.id);
                    if (!before) changes.push({type: 'add', id: record.id, to});
                    else {
                        if (JSON.stringify(before.record) !== JSON.stringify(record)) changes.push({type: 'change', id: record.id, from: before.i, to});
                        if (before.i !== to) changes.push({type: 'move', id: record.id, from: before.i, to});
                    }
                });
                previous = structuredClone(items);
                if (!initialized || changes.length) callback(items, changes);
                initialized = true;
            } catch (error) {
                if (closed) return;
                if ([400, 401, 403, 404].includes(error?.status)) {
                    const removed = previous.map((record, from) => ({type: 'remove', id: record.id, from}));
                    previous = [];
                    if (removed.length) callback([], removed);
                    await close();
                }
                onError?.(error);
                if (!initialized) throw error;
            } finally {
                running = false;
                if (dirty && !closed) refresh();
            }
        }
        function refresh() {
            if (closed) return;
            dirty = true;
            if (!running && !timer) timer = setTimeout(() => {
                timer = undefined;
                read().catch(() => {});
            }, 35);
        }
        unsubAuth = client.authStore?.onChange(() => {
            if (authorized() || closed) return;
            const removed = previous.map((record, from) => ({type: 'remove', id: record.id, from}));
            previous = [];
            void close();
            callback([], removed);
        });
        try {
            // Register before reading. An event during a read schedules another
            // read; a stream reconnect and periodic catch-up also close gaps.
            unsubConnect = await client.realtime.subscribe('PB_CONNECT', refresh);
            if (closed) { await unsubConnect(); return close; }
            unsubTopic = await client.realtime.subscribe(name, refresh);
            if (closed) { await unsubTopic(); return close; }
            clearTimeout(timer); timer = undefined;
            await read();
            if (!closed) {
                catchup = setInterval(refresh, 15000);
                globalThis.addEventListener?.('online', refresh);
            }
            return close;
        } catch (error) { await close(); throw error; }
    }

    return {subscribeList, topic};
}
