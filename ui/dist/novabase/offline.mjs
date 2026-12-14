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
    constructor({baseURL = location.origin, authCollectionId, accountId, collection, getToken}) {
        const base = new URL(baseURL);
        if (!['https:', 'http:'].includes(base.protocol) || base.username || base.password || base.search || base.hash) throw new Error('Invalid NovaBase URL');
        if (!/^[A-Za-z][A-Za-z0-9_]{0,99}$/.test(collection) || typeof getToken !== 'function') throw new Error('A collection and token callback are required');
        const root = base.href.replace(/\/$/, '');
        this.#identity = [safeID(authCollectionId), safeID(accountId)];
        this.#scope = JSON.stringify([root, ...this.#identity, collection]);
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
    async #request(path, options = {}) {
        const token = this.#token();
        const res = await fetch(this.#path + path, {
            cache: 'no-store', credentials: 'omit', redirect: 'error', ...options,
            headers: {'Authorization': token, 'Content-Type': 'application/json', ...options.headers},
        });
        if (this.#token() !== token) throw new Error('The active session changed during sync');
        const data = res.status === 204 ? null : await res.json();
        return [res.status, data];
    }
    async list() {
        this.#token();
        return this.#cache(s => {
            const result = new Map(Object.entries(s.records).map(([id, r]) => [id, {...r, status: 'synced'}]));
            for (const [id, op] of Object.entries(s.pending)) {
                if (op.kind === 'delete' && !op.conflict) { result.delete(id); continue; }
                result.set(id, {id, values: {...result.get(id)?.values, ...op.values}, status: op.conflict ? 'conflict' : 'pending', conflict: op.conflict});
            }
            return {result: [...result.values()]};
        });
    }
    async #queue(id, kind, values) {
        this.#token(); safeID(id);
        return this.#exclusive(() => this.#cache(s => {
            const current = own(s.records, id);
            const prior = own(s.pending, id);
            if (prior?.conflict) throw new Error('Resolve the conflict first');
            if (kind !== 'create' && !current && !prior) throw new Error('Record is not cached');
            if (prior?.kind === 'delete') throw new Error('Record is queued for deletion');
            if (kind === 'delete' && prior?.kind === 'create' && !prior.attempted) delete s.pending[id];
            else if (prior?.kind === 'create' && prior.attempted) throw new Error('Reconnect and confirm the pending create first');
            else {
                const action = prior?.kind === 'create' ? 'create' : kind;
                Object.defineProperty(s.pending, id, {value: {kind: action, rev: prior?.rev ?? current?.revision,
                    values: action === 'delete' ? undefined : {...prior?.values, ...values}}, enumerable: true, writable: true, configurable: true});
            }
            return {save: s, result: id};
        }));
    }
    create(values) { return this.#queue(recordID(), 'create', fieldMap(values)); }
    update(id, changes) { return this.#queue(id, 'update', fieldMap(changes)); }
    remove(id) { return this.#queue(id, 'delete'); }
    discard(id) {
        this.#token(); safeID(id);
        return this.#exclusive(() => this.#cache(s => { delete s.pending[id]; return {save: s}; }));
    }
    purge() { return this.#exclusive(() => this.#cache(() => ({remove: true}))); }
    async sync() {
        this.#token();
        return this.#exclusive(async () => {
            const visible = new Map();
            let cursor = '';
            for (let page = 0; ; page++) {
                if (page >= 200) throw new Error('Offline cache limit: at most 10,000 visible records per collection');
                const [status, data] = await this.#request(`?after=${encodeURIComponent(cursor)}`);
                if (status === 401 || status === 403 || status === 404) await this.#cache(() => ({remove: true}));
                if (status !== 200) throw new Error(`Offline list failed (${status})`);
                for (const row of data.items) visible.set(row.id, row);
                if (!data.nextCursor) break;
                cursor = data.nextCursor;
            }
            const pending = await this.#cache(s => {
                for (const [id, op] of Object.entries(s.pending)) {
                    if (op.kind !== 'create' && !visible.has(id)) delete s.pending[id];
                }
                s.records = Object.fromEntries(visible);
                return {save: s, result: s.pending};
            });
            const result = {applied: 0, conflicts: 0};
            for (const [id, op] of Object.entries(pending)) {
                if (op.conflict) { result.conflicts++; continue; }
                const path = '/' + encodeURIComponent(id);
                if (op.kind === 'create') {
                    await this.#cache(s => { s.pending[id].attempted = true; return {save: s}; });
                }
                const [status, data] = await (op.kind === 'create'
                    ? this.#request('', {method: 'POST', body: JSON.stringify({id, values: op.values})})
                    : op.kind === 'update'
                    ? this.#request(path, {method: 'PATCH', body: JSON.stringify({revision: op.rev, changes: op.values})})
                    : this.#request(path, {method: 'DELETE', headers: {'If-Match': op.rev}}));
                if (status === 401) { await this.#cache(() => ({remove: true})); throw new Error('Sign in again to sync'); }
                if (status === 429 || status >= 500) throw new Error(`Sync paused (${status}); unsent changes are still queued`);
                await this.#cache(s => {
                    if (status === 409) {
                        s.pending[id].conflict = data;
                        if (data.revision) s.records[id] = data;
                        result.conflicts++;
                    } else if (status === 400 && op.kind === 'create') {
                        s.pending[id].conflict = {message: 'Create rejected. Check your permissions and required fields.'};
                        result.conflicts++;
                    } else {
                        if (status === 200 && data?.revision) Object.defineProperty(s.records, id, {value: data, enumerable: true, writable: true, configurable: true});
                        else if ([200, 204, 403, 404].includes(status)) delete s.records[id];
                        else { s.pending[id].conflict = {message: `Write rejected (${status})`}; result.conflicts++; return {save: s}; }
                        delete s.pending[id];
                        if (status === 200 || status === 204) result.applied++;
                    }
                    return {save: s};
                });
            }
            return result;
        });
    }
}
