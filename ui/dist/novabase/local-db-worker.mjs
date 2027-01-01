// Runs SQLite off the page's main thread. One worker owns one database.
// The vendored build exports its initializer under this short name.
import {t as sqlite3InitModule} from './sqlite/sqlite3.mjs';

const registry = '_nb_mirrors';
const identifier = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
let sqlite3, db, pool;

const quote = (name) => {
    if (typeof name !== 'string' || !identifier.test(name) || name.toLowerCase() === registry) {
        throw new Error('Invalid table or column name');
    }
    return `"${name}"`;
};
const run = (sql, params) => db.exec({
    sql, rowMode: 'object', returnValue: 'resultRows',
    ...(params && (!Array.isArray(params) || params.length) ? {bind: params} : {}),
});
const cell = (value) => value === undefined ? null
    : typeof value === 'boolean' ? Number(value)
    : value !== null && typeof value === 'object' ? JSON.stringify(value)
    : value;

const ops = {
    async open({name, memory}) {
        sqlite3 = await sqlite3InitModule();
        if (memory) db = new sqlite3.oo1.DB(':memory:');
        else {
            pool = await sqlite3.installOpfsSAHPoolVfs({name: `nb-${name}`, directory: `/.novabase-local/${name}`});
            db = new pool.OpfsSAHPoolDb('/local.sqlite3');
        }
        return {version: sqlite3.version.libVersion};
    },
    exec: ({sql, params}) => run(sql, params),
    batch: ({statements}) => db.transaction(() => statements.map(s => run(s.sql, s.params))),
    // Replaces one mirrored table in a single transaction, so readers see the
    // previous copy or the new one and never a partial load.
    mirror: ({table, rows}) => db.transaction(() => {
        const target = quote(table);
        run(`CREATE TABLE IF NOT EXISTS ${registry}(name TEXT PRIMARY KEY COLLATE NOCASE)`);
        const owned = run(`SELECT 1 FROM ${registry} WHERE name=?`, [table]).length;
        if (!owned && run('SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE', [table]).length) {
            throw new Error('A local table of that name already exists and is not a mirror');
        }
        const columns = [...new Set(rows.flatMap(row => Object.keys(row.values ?? {})))]
            .filter(key => key !== 'id' && key !== '_status').sort();
        const names = ['"id"', ...columns.map(quote), '"_status"'];
        run(`DROP TABLE IF EXISTS ${target}`);
        run(`CREATE TABLE ${target}(${['"id" PRIMARY KEY', ...names.slice(1)].join(',')})`);
        const insert = `INSERT INTO ${target}(${names.join(',')}) VALUES (${names.map(() => '?').join(',')})`;
        for (const row of rows) {
            const values = row.values ?? {};
            run(insert, [row.id, ...columns.map(k => cell(Object.hasOwn(values, k) ? values[k] : null)), row.status ?? null]);
        }
        run(`INSERT OR IGNORE INTO ${registry}(name) VALUES (?)`, [table]);
        return rows.length;
    }),
    close() { db?.close(); db = undefined; },
    async destroy() {
        db?.close();
        db = undefined;
        if (pool) await pool.removeVfs();
    },
};

// Requests run one at a time, in the order the page sent them.
let queue = Promise.resolve();
self.onmessage = ({data: {id, op, args}}) => {
    queue = queue.then(async () => {
        try {
            if (op !== 'open' && !db) throw new Error('Local database is not open');
            self.postMessage({id, result: await ops[op](args ?? {})});
        } catch (error) {
            self.postMessage({id, error: String(error?.message ?? error)});
        }
    });
};
