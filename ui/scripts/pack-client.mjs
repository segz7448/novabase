import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { gzipSync } from "node:zlib";

// Vite builds this same self-hosted npm archive on Linux and Windows. No
// platform tar binaries, registry publish, clocks, or absolute paths.
const root = fileURLToPath(new URL("../public/novabase/", import.meta.url));
const manifest = {
    name: "@novabase/client",
    version: "0.1.0",
    private: true,
    type: "module",
    exports: { ".": "./project.mjs", "./push": "./push.mjs" },
    description: "NovaBase project bootstrap client served by your NovaBase instance",
};
const files = [
    ["package.json", Buffer.from(JSON.stringify(manifest, null, 2) + "\n")],
    ["project.mjs", await readFile(join(root, "project.mjs"))],
    ["push.mjs", await readFile(join(root, "push.mjs"))],
];
function tarEntry(name, data) {
    const header = Buffer.alloc(512);
    const put = (s, where) => header.write(s, where, "ascii");
    const octal = (n, size) => n.toString(8).padStart(size - 1, "0") + "\0";
    put("package/" + name, 0);
    put(octal(0o644, 8), 100);
    put(octal(0, 8), 108);
    put(octal(0, 8), 116);
    put(octal(data.length, 12), 124);
    put(octal(0, 12), 136);
    put("        ", 148);
    put("0", 156);
    put("ustar\0", 257);
    put("00", 263);
    put(header.reduce((sum, byte) => sum + byte, 0).toString(8).padStart(6, "0") + "\0 ", 148);
    return [header, data, Buffer.alloc((512 - data.length % 512) % 512)];
}
const tar = Buffer.concat([...files.flatMap(([name, data]) => tarEntry(name, data)), Buffer.alloc(1024)]);
const archive = gzipSync(tar, { level: 0 });
archive[9] = 255;
await writeFile(join(root, "novabase-client.tgz"), archive);
