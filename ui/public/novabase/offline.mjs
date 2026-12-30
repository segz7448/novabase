/** Device-local offline collections. The application supplies its current auth token. */
const alphabet = 'abcdefghijklmnopqrstuvwxyz0123456789';
function recordID() {
    let value = '';
    while (value.length < 15) {
        for (const n of crypto.getRandomValues(new Uint8Array(24))) {
            if (n < 252 && value.length < 15) value += alphabet[n % 36];
        }
    }
    return value;
}
function baseFor(edits, prior, current, revision) {
    const confirmed = current?.revision === revision ? current.values : {};
    const base = {};
    for (const key of Object.keys(edits)) {
        if (Object.hasOwn(prior?.baseValues ?? {}, key)) Object.defineProperty(base, key, {value: prior.baseValues[key], enumerable: true});
        else if (Object.hasOwn(confirmed ?? {}, key)) Object.defineProperty(base, key, {value: confirmed[key], enumerable: true});
        else return undefined;
    }
    return base;
}
function openDB() {
    return new Promise((resolve, reject) => {
        const r = indexedDB.open('novabase-offline-v1', 1);
        r.onupgradeneeded = () => r.result.createObjectStore('scopes');
        r.onsuccess = () => resolve(r.result);
        r.onerror = () => reject(r.error);
    });
}
function safeID(id) {
    if (typeof id !== 'string' || !/^[a-zA-Z0-9_]{1,255}$/.test(id)) throw new Error('Invalid record ID');
    return id;
}
const own = (obj, key) => Object.hasOwn(obj, key) ? obj[key] : undefined;
const fieldMap = (value) => {
    if (!value || Object.getPrototypeOf(value) !== Object.prototype) throw new TypeError('Pass a plain object of field values');
    return JSON.parse(JSON.stringify(value));
};

export class OfflineCollection {
    #db;
    #scope;
    #path;
    #lock;
    #getToken;
    #identity;
    #collection;
    #slice;
    #setsPath;
    #listeners = new Set();
    #channel;
    constructor({baseURL = location.origin, authCollectionId, accountId, collection, getToken, slice}) {
        const base = new URL(baseURL);
        if (!['https:', 'http:'].includes(base.protocol) || base.username || base.password || base.search || base.hash) throw new Error('Invalid NovaBase URL');
        if (!/^[A-Za-z][A-Za-z0-9_]{0,99}$/.test(collection) || typeof getToken !== 'function') throw new Error('A collection and token callback are required');
        const root = base.href.replace(/\/$/, '');
        this.#collection = collection;
        this.#setsPath = `${root}/api/novabase/sync/change-sets`;
        this.#identity = [safeID(authCollectionId), safeID(accountId)];
        if (slice !== undefined) {
            if (!slice || !/^[A-Za-z_][A-Za-z0-9_]{0,99}$/.test(slice.field) ||
                !['string', 'boolean', 'number'].includes(typeof slice.equals) ||
                (typeof slice.equals === 'number' && !Number.isFinite(slice.equals))) throw new TypeError('A slice requires a field and string, number or boolean equals value');
            this.#slice = {field: slice.field, equals: slice.equals};
        }
        this.#scope = JSON.stringify([root, ...this.#identity, collection, ...(this.#slice ? [[this.#slice.field, this.#slice.equals]] : [])]);
        this.#path = `${root}/api/novabase/sync/${encodeURIComponent(collection)}`;
        this.#getToken = getToken;
        this.#db = openDB();
        this.#lock = `novabase-sync:${this.#scope}`;
    }
    async #cache(fn) {
        const db = await this.#db;
        return new Promise((resolve, reject) => {
            let result;
            const tx = db.transaction('scopes', 'readwrite');
            tx.oncomplete = () => resolve(result);
            tx.onabort = tx.onerror = () => reject(tx.error ?? new Error('Offline cache transaction failed'));
            const store = tx.objectStore('scopes');
            const req = store.get(this.#scope);
            req.onsuccess = () => {
                try {
                    result = fn(req.result ?? {records: {}, pending: {}});
                    if (result.remove) store.delete(this.#scope);
                    else if (result.save) store.put(result.save, this.#scope);
                } catch (error) { tx.abort(); reject(error); }
            };
        }).then(r => r.result);
    }
    #exclusive(fn) {
        if (!navigator.locks) throw new Error('Web Locks are required to use the offline cache safely');
        return navigator.locks.request(this.#lock, fn);
    }
    #token() {
        const token = this.#getToken();
        let info;
        try { info = JSON.parse(atob(token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/'))); } catch { throw new Error('Sign in to this offline account first'); }
        if (info.collectionId !== this.#identity[0] || info.id !== this.#identity[1] || info.type !== 'auth') throw new Error('The active account does not match this cache');
        return token;
    }
    async #request(path, options = {}, base = this.#path) {
        const token = this.#token();
        const res = await fetch(base + path, {
            cache: 'no-store', credentials: 'omit', redirect: 'error', ...options,
            headers: {'Authorization': token, 'Content-Type': 'application/json', ...options.headers},
        });
        if (this.#token() !== token) throw new Error('The active session changed during sync');
        const data = res.status === 204 ? null : await res.json();
        return [res.status, data];
    }
    #matches(row) {
        return !this.#slice || (row?.values && Object.hasOwn(row.values, this.#slice.field) && row.values[this.#slice.field] === this.#slice.equals);
    }
    async #state() {
        const token = this.#token();
        const state = await this.#cache(s => {
            const rows = new Map(Object.entries(s.records).map(([id, r]) => [id, {...r, status: 'synced'}]));
            const changes = [];
            const overlay = (id, op, group) => {
                const status = op.conflict ? 'conflict' : 'pending';
                changes.push({id, kind: op.kind, status, conflict: op.conflict, group});
                if (op.kind === 'delete' && !op.conflict) rows.delete(id);
                else rows.set(id, {id, revision: rows.get(id)?.revision, values: {...rows.get(id)?.values, ...op.values}, status, conflict: op.conflict});
            };
            for (const [id, op] of Object.entries(s.pending)) overlay(id, op);
            for (const [id, group] of Object.entries(s.groups ?? {})) {
                for (const op of group.operations) if (op.collection === this.#collection) overlay(op.id, {...op, conflict: group.conflict}, id);
            }
            return {result: {items: [...rows.values()].filter(row => this.#matches(row)), changes}};
        });
        if (this.#token() !== token) throw new Error('The active session changed');
        return state;
    }
    async list() { return (await this.#state()).items; }
    #emit(kind) {
        for (const listener of this.#listeners) listener(kind);
        if (this.#channel) this.#channel.postMessage(kind);
        else if (globalThis.BroadcastChannel) {
            const channel = new BroadcastChannel(this.#lock);
            channel.postMessage(kind);
            channel.close();
        }
    }
    async #queue(id, kind, values) {
        this.#token(); safeID(id);
        const result = await this.#exclusive(() => this.#cache(s => {
            const current = own(s.records, id);
            const prior = own(s.pending, id);
            if (Object.values(s.groups ?? {}).some(g => g.operations.some(op => op.collection === this.#collection && op.id === id))) throw new Error('Record belongs to a queued change set');
            if (prior?.conflict) throw new Error('Resolve the conflict first');
            if (prior?.attempted) throw new Error('Reconnect and reconcile the pending write first');
            if (kind !== 'create' && !current && !prior) throw new Error('Record is not cached');
            if (prior?.kind === 'delete') throw new Error('Record is queued for deletion');
            if (kind === 'delete' && prior?.kind === 'create') delete s.pending[id];
            else {
                const action = prior?.kind === 'create' ? 'create' : kind;
                const rev = prior?.rev ?? current?.revision;
                const edits = action === 'delete' ? undefined : {...prior?.values, ...values};
                const baseValues = action === 'update' ? baseFor(edits, prior, current, rev) : undefined;
                Object.defineProperty(s.pending, id, {value: {kind: action, rev,
                    requestId: prior?.requestId ?? crypto.randomUUID(), values: edits, baseValues}, enumerable: true, writable: true, configurable: true});
            }
            return {save: s, result: id};
        }));
        this.#emit('edit');
        return result;
    }
    create(values) { return this.#queue(recordID(), 'create', fieldMap(values)); }
    update(id, changes) { return this.#queue(id, 'update', fieldMap(changes)); }
    remove(id) { return this.#queue(id, 'delete'); }
    async discard(id) {
        this.#token(); safeID(id);
        await this.#exclusive(() => this.#cache(s => {
            const op = own(s.pending,id);
            if (op?.attempted && !op.conflict) throw new Error('Reconcile the attempted write before discarding');
            delete s.pending[id]; return {save:s};
        }));
        this.#emit('edit');
    }
    async purge() {
        await this.#exclusive(() => this.#cache(() => ({remove: true})));
        this.#emit('cache');
    }
    // This instance owns the durable outbox. Operations may target another
    // opted-in collection; only this instance's collection is overlaid here.
    async queueChangeSet(operations) {
        this.#token();
        if (!Array.isArray(operations) || !operations.length || operations.length > 25) throw new RangeError('Pass 1 to 25 operations');
        const seen = new Set();
        const prepared = operations.map(raw => {
            const {kind, collection = this.#collection, revision} = raw;
            if (!/^[A-Za-z][A-Za-z0-9_]{0,99}$/.test(collection) || !['create', 'update', 'delete'].includes(kind)) throw new Error('Invalid operation');
            const id = safeID(raw.id ?? (kind === 'create' && recordID()));
            if (kind === 'create' && !/^[a-z0-9]{15}$/.test(id)) throw new Error('Offline create IDs require 15 lowercase letters or digits');
            const key = collection + '/' + id;
            if (seen.has(key)) throw new Error('Duplicate record in change set');
            seen.add(key);
            if (kind !== 'create' && (typeof revision !== 'string' || revision.length !== 32)) throw new Error('A cached revision is required');
            return {kind, collection, id, revision, values: kind === 'delete' ? undefined : fieldMap(raw.values ?? {})};
        });
        const id = crypto.randomUUID();
        await this.#exclusive(() => this.#cache(s => {
            s.groups ??= {};
            if (prepared.some(op => (op.collection === this.#collection && own(s.pending, op.id)) ||
                Object.values(s.groups).some(group => group.operations.some(x => x.collection === op.collection && x.id === op.id)))) throw new Error('Record already has an offline write');
            s.groups[id] = {operations: prepared};
            return {save: s};
        }));
        this.#emit('edit');
        return {id, operations: prepared};
    }
    async discardChangeSet(id) {
        this.#token();
        if (!/^[a-f0-9-]{36}$/.test(id)) throw new Error('Invalid change set ID');
        await this.#exclusive(() => this.#cache(s => {
            const group = s.groups?.[id];
            if (group?.attempted && !group.conflict) throw new Error('Reconcile the attempted change set before discarding');
            delete s.groups?.[id]; return {save:s};
        }));
        this.#emit('edit');
    }
    async #sendGroup(id, operations) {
        return this.#request('', {method: 'POST', body: JSON.stringify({id, operations})}, this.#setsPath);
    }
    async sync() {
        this.#token();
        try { return await this.#exclusive(async () => {
            const result = {applied: 0, conflicts: 0};
            const committedGroups = [];
            const groups = await this.#cache(s => ({result: s.groups ?? {}}));
            for (const [id, group] of Object.entries(groups)) {
                if (group.conflict) { result.conflicts++; continue; }
                await this.#cache(s => { s.groups[id].attempted = true; return {save: s}; });
                const [status, data] = await this.#sendGroup(id, group.operations);
                if (status === 401) throw new Error('Sign in again to sync');
                if (status === 429 || status >= 500) throw new Error(`Sync paused (${status}); unsent changes are still queued`);
                await this.#cache(s => {
                    if (status === 200 && data?.committed && data.id === id) {
                        committedGroups.push(id);
                        result.groupsApplied = (result.groupsApplied ?? 0) + 1;
                    } else {
                        s.groups[id].conflict = {message: 'Change set was rejected; no rows were applied', code: data?.code, operation: data?.operation};
                        result.conflicts++;
                    }
                    return {save: s};
                });
            }
            const visible = new Map();
            let cursor = '';
            for (let page = 0; ; page++) {
                if (page >= 200) throw new Error('Offline cache limit: at most 10,000 visible records per collection');
                const [status, data] = await (this.#slice
                    ? this.#request('/slice', {method: 'POST', body: JSON.stringify({...this.#slice, cursor})})
                    : this.#request(`?after=${encodeURIComponent(cursor)}`));
                if (status === 401 || status === 403 || status === 404) await this.#cache(() => ({remove: true}));
                if (status !== 200) throw new Error(`Offline list failed (${status})`);
                for (const row of data.items) if (this.#matches(row)) visible.set(row.id, row);
                if (!data.nextCursor) break;
                cursor = data.nextCursor;
            }
            const pending = await this.#cache(s => {
                for (const [id, op] of Object.entries(s.pending)) {
                    if (!op.requestId && op.kind !== 'create' && !visible.has(id)) delete s.pending[id];
                }
                s.records = Object.fromEntries(visible);
                for (const id of committedGroups) delete s.groups[id];
                return {save: s, result: s.pending};
            });
            for (const [id, op] of Object.entries(pending)) {
                if (op.conflict) { result.conflicts++; continue; }
                const path = '/' + encodeURIComponent(id);
                if (op.requestId) {
                    await this.#cache(s => { s.pending[id].attempted = true; return {save: s}; });
                    const [status, reply] = await this.#sendGroup(op.requestId, [{kind: op.kind, id, collection: this.#collection, revision: op.rev, values: op.values, baseValues: op.baseValues}]);
                    if (status === 401 || status === 429 || status >= 500) throw new Error(`Sync paused (${status}); changes remain queued`);
                    if (status === 200 && reply?.committed && reply.id === op.requestId) {
                        // If the read or acknowledgement is lost, keep the exact
                        // operation for replay. Do not guess a post-write revision.
                        const [viewStatus, record] = await this.#request(path);
                        if (viewStatus !== 200 && ![403, 404].includes(viewStatus)) throw new Error(`Could not verify committed row (${viewStatus})`);
                        await this.#cache(s => {
                            if (viewStatus === 200 && record?.revision && this.#matches(record)) Object.defineProperty(s.records, id, {value: record, enumerable: true, writable: true, configurable: true});
                            else delete s.records[id];
                            delete s.pending[id];
                            return {save: s};
                        });
                        result.applied++;
                    } else {
                        await this.#cache(s => {
                            // Keep the proposed values only if the record is still
                            // visible (creates do not have existing server values).
                            if (!visible.has(id) && op.kind !== 'create') { s.pending[id].values = undefined; s.pending[id].baseValues = undefined; }
                            s.pending[id].conflict = {...visible.get(id), code: reply?.code, message: 'Write rejected; review the current record before retrying'};
                            return {save: s};
                        });
                        result.conflicts++;
                    }
                    continue;
                }
                if (op.kind === 'create') {
                    await this.#cache(s => { s.pending[id].attempted = true; return {save: s}; });
                }
                const [status, data] = await (op.kind === 'create'
                    ? this.#request('', {method: 'POST', body: JSON.stringify({id, values: op.values})})
                    : op.kind === 'update'
                    ? this.#request(path, {method: 'PATCH', body: JSON.stringify({revision: op.rev, changes: op.values, baseValues: op.baseValues})})
                    : this.#request(path, {method: 'DELETE', headers: {'If-Match': op.rev}}));
                if (status === 401) { await this.#cache(() => ({remove: true})); throw new Error('Sign in again to sync'); }
                if (status === 429 || status >= 500) throw new Error(`Sync paused (${status}); unsent changes are still queued`);
                await this.#cache(s => {
                    if (status === 409) {
                        s.pending[id].conflict = data;
                        if (data.revision && this.#matches(data)) s.records[id] = data;
                        else delete s.records[id];
                        result.conflicts++;
                    } else if (status === 400 && op.kind === 'create') {
                        s.pending[id].conflict = {message: 'Create rejected. Check your permissions and required fields.'};
                        result.conflicts++;
                    } else {
                        if (status === 200 && data?.revision && this.#matches(data)) Object.defineProperty(s.records, id, {value: data, enumerable: true, writable: true, configurable: true});
                        else if ([200, 204, 403, 404].includes(status)) delete s.records[id];
                        else { s.pending[id].conflict = {message: `Write rejected (${status})`}; result.conflicts++; return {save: s}; }
                        delete s.pending[id];
                        if (status === 200 || status === 204) result.applied++;
                    }
                    return {save: s};
                });
            }
            return result;
        }); } finally { this.#emit('cache'); }
    }

    // Cached state first, then authoritative and local changes on one stream.
    // The supplied client must belong to the same endpoint/account as this cache.
    watch(client, callback, {onError} = {}) {
        const getIdentity = () => {
            this.#token();
            const auth = client.authStore;
            const liveOrigin = new URL(client.baseURL, location.href).href.replace(/\/$/, '');
            if (`${liveOrigin}/api/novabase/sync/change-sets` !== this.#setsPath || !auth || auth.record?.id !== this.#identity[1] || auth.record?.collectionId !== this.#identity[0] || auth.token !== this.#getToken()) throw new Error('Live client identity does not match offline cache');
        };
        getIdentity();
        let closed = false, confirmed = false, syncing = false, again = false, timer, interval, stopTopic, stopConnect, stopAuth;
        let generation = 0;
        const emit = async () => {
            if (closed) return;
            const request = ++generation;
            try {
                getIdentity();
                const s = await this.#state();
                getIdentity();
                if (closed || request !== generation) return;
                const items = s.items.map(r => ({...r, status: r.status === 'synced' ? (confirmed ? 'confirmed' : 'cached') : r.status}));
                callback({items, changes: s.changes, source: confirmed ? 'server' : 'cache'});
            } catch (error) { if (!closed) onError?.(error); }
        };
        const pump = async () => {
            if (closed || syncing || globalThis.navigator?.onLine === false) return;
            syncing = true;
            again = false;
            try { getIdentity(); await this.sync(); getIdentity(); confirmed = true; }
            catch (error) { confirmed = false; if (!closed) onError?.(error); }
            finally {
                syncing = false;
                void emit();
                if (again) refresh();
            }
        };
        function refresh() {
            if (closed) return;
            again = true;
            if (!syncing && !timer) timer = setTimeout(() => { timer = undefined; void pump(); }, 80);
        }
        const offline = () => { confirmed = false; void emit(); };
        const changed = (kind) => { void emit(); if (kind === 'edit') refresh(); };
        const detach = async () => {
            if (closed) return;
            closed = true;
            clearInterval(interval);
            clearTimeout(timer);
            this.#listeners.delete(changed);
            if (!this.#listeners.size && this.#channel) { this.#channel.close(); this.#channel = undefined; }
            globalThis.removeEventListener?.('online', refresh);
            globalThis.removeEventListener?.('offline', offline);
            stopAuth?.();
            await Promise.allSettled([stopTopic?.(), stopConnect?.()]);
        };
        this.#listeners.add(changed);
        if (!this.#channel && globalThis.BroadcastChannel) {
            this.#channel = new BroadcastChannel(this.#lock);
            this.#channel.onmessage = event => { for (const fn of this.#listeners) fn(event.data); };
        }
        stopAuth = client.authStore.onChange(() => {
            try { getIdentity(); }
            catch { void detach(); callback({items: [], changes: [], source: 'signed-out'}); }
        });
        globalThis.addEventListener?.('online', refresh);
        globalThis.addEventListener?.('offline', offline);
        interval = setInterval(refresh, 15000);
        void (async () => {
            await emit();
            refresh();
            try {
                if (closed) return;
                stopTopic = await client.realtime.subscribe('novabase-live/' + this.#collection + '?invalidate=1', refresh);
                if (closed) { await stopTopic(); return; }
                stopConnect = await client.realtime.subscribe('PB_CONNECT', refresh);
                if (closed) { await stopConnect(); return; }
                refresh();
            } catch (error) { if (!closed) onError?.(error); }
        })();
        return detach;
    }
}
