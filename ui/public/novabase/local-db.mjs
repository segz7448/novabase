/**
 * A SQLite database inside the browser: SQL over data kept on the device,
 * with or without a connection. It is a local copy, not a replica: writes made
 * here stay here. Send changes to the server with OfflineCollection.
 */
const namePattern = /^[a-z0-9][a-z0-9_-]{0,63}$/;

// Held until release() is called, so only one tab owns a stored database.
function hold(name) {
    if (!navigator.locks) return Promise.reject(new Error('Web Locks are required for a stored local database'));
    return new Promise((resolve, reject) => {
        navigator.locks.request(`novabase-local:${name}`, {ifAvailable: true}, lock => {
            if (!lock) return reject(new Error('This local database is already open'));
            return new Promise(release => resolve(release));
        }).catch(reject);
    });
}

export class LocalDatabase {
    #worker;
    #release;
    #waiting = new Map();
    #next = 0;
    #closed = false;

    /**
     * Use a name that includes the signed-in account, and call destroy() on
     * sign-out. memory: true keeps nothing after the page closes.
     */
    static async open({name, memory = false} = {}) {
        if (!namePattern.test(name ?? '')) throw new Error('Name a local database with lowercase letters, digits, _ or -');
        if (!memory && !navigator.storage?.getDirectory) {
            throw new Error('This browser cannot store a local database; pass memory: true for a temporary one');
        }
        const db = new LocalDatabase();
        db.#release = memory ? undefined : await hold(name);
        db.persistent = !memory;
        try {
            db.#worker = new Worker(new URL('./local-db-worker.mjs', import.meta.url), {type: 'module'});
            db.#worker.onmessage = ({data}) => {
                const request = db.#waiting.get(data.id);
                db.#waiting.delete(data.id);
                if ('error' in data) request?.reject(new Error(data.error));
                else request?.resolve(data.result);
            };
            db.#worker.onerror = () => db.#stop(new Error('The local database worker failed'));
            db.version = (await db.#send('open', {name, memory})).version;
        } catch (error) {
            db.#stop(error);
            throw error;
        }
        return db;
    }

    #send(op, args) {
        if (this.#closed) return Promise.reject(new Error('Local database is closed'));
        const id = ++this.#next;
        return new Promise((resolve, reject) => {
            this.#waiting.set(id, {resolve, reject});
            try { this.#worker.postMessage({id, op, args}); }
            catch (error) { this.#waiting.delete(id); reject(error); }
        });
    }

    #stop(error) {
        this.#closed = true;
        this.#worker?.terminate();
        for (const request of this.#waiting.values()) request.reject(error);
        this.#waiting.clear();
        this.#release?.();
        this.#release = undefined;
    }

    /** Runs SQL with bound parameters and returns rows as objects. */
    exec(sql, params) { return this.#send('exec', {sql, params}); }

    /** Runs [{sql, params}] in one transaction: all of them or none. */
    batch(statements) { return this.#send('batch', {statements}); }

    /** Replaces a local table with rows from OfflineCollection.list(). */
    mirror(table, rows) { return this.#send('mirror', {table, rows}); }

    async close() {
        if (this.#closed) return;
        try { await this.#send('close'); }
        finally { this.#stop(new Error('Local database is closed')); }
    }

    /** Deletes the stored database from this device. */
    async destroy() {
        try { await this.#send('destroy'); }
        finally { this.#stop(new Error('Local database is closed')); }
    }
}
