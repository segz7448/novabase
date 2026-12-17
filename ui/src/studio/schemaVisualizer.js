// NovaBase Studio: schema visualizer. Draws every collection as a card
// (fields + types) with lines for relation fields, read from the real
// collections API. Layout is a simple grid; lines are an SVG overlay.

const CARD_W = 230;
const GAP_X = 70;
const GAP_Y = 40;
const HEAD_H = 34;
const ROW_H = 22;
const MAX_ROWS = 12;

const TYPE_ICON = {
    relation: "ri-links-line",
    text: "ri-text",
    number: "ri-hashtag",
    bool: "ri-toggle-line",
    email: "ri-mail-line",
    file: "ri-image-line",
    json: "ri-braces-line",
    date: "ri-calendar-line",
    autodate: "ri-calendar-line",
    select: "ri-list-check",
    editor: "ri-edit-box-line",
    url: "ri-link",
    password: "ri-lock-password-line",
};

export function schemaVisualizer() {
    const state = { collections: [], showSystem: false, cols: 4 };
    let stage = null;
    let statusEl = null;

    function setStatus(msg, kind) {
        if (statusEl) {
            statusEl.textContent = msg || "";
            statusEl.className = "studio-settings-status " + (kind || "");
        }
    }

    function visible() {
        const list = state.showSystem
            ? state.collections
            : state.collections.filter((c) => !c.system && !String(c.name).startsWith("_"));
        return list.slice().sort((a, b) => a.name.localeCompare(b.name));
    }

    function layout(list) {
        // column-major masonry: place each card in the currently shortest column
        const heights = new Array(state.cols).fill(0);
        const pos = {};
        for (const c of list) {
            const rows = Math.min(c.fields.length, MAX_ROWS) + (c.fields.length > MAX_ROWS ? 1 : 0);
            const h = HEAD_H + rows * ROW_H + 8;
            let col = 0;
            for (let i = 1; i < heights.length; i++) if (heights[i] < heights[col]) col = i;
            pos[c.id] = { x: col * (CARD_W + GAP_X), y: heights[col], h };
            heights[col] += h + GAP_Y;
        }
        return { pos, width: state.cols * (CARD_W + GAP_X) - GAP_X, height: Math.max(...heights, 100) };
    }

    function render() {
        if (!stage) return;
        const list = visible();
        const { pos, width, height } = layout(list);
        const ids = new Set(list.map((c) => c.id));
        const cards = list.map((c) => {
            const p = pos[c.id];
            const shown = c.fields.slice(0, MAX_ROWS);
            const el = t.div(
                { className: "studio-erd-card" + (c.system ? " system" : "") },
                t.div(
                    { className: "studio-erd-head" },
                    t.span({ className: "studio-erd-name" }, c.name),
                    t.span({ className: "studio-erd-type" }, c.type),
                ),
                ...shown.map((f) => {
                    const row = t.div(
                        { className: "studio-erd-row" + (f.type == "relation" ? " rel" : "") },
                        t.i({ className: TYPE_ICON[f.type] || "ri-checkbox-blank-line", ariaHidden: true }),
                        t.span({ className: "studio-erd-field" }, f.name),
                        t.span({ className: "studio-erd-ftype" }, f.type),
                    );
                    return row;
                }),
                c.fields.length > MAX_ROWS
                    ? t.div({ className: "studio-erd-more" }, `+${c.fields.length - MAX_ROWS} more fields`)
                    : null,
            );
            el.style.left = p.x + "px";
            el.style.top = p.y + "px";
            el.style.width = CARD_W + "px";
            el.setAttribute("data-collection", c.name);
            return el;
        });

        // relation lines
        let paths = "";
        let relCount = 0;
        for (const c of list) {
            const sp = pos[c.id];
            const shown = c.fields.slice(0, MAX_ROWS);
            shown.forEach((f, i) => {
                if (f.type != "relation" || !ids.has(f.collectionId)) return;
                const tp = pos[f.collectionId];
                const y1 = sp.y + HEAD_H + i * ROW_H + ROW_H / 2;
                const toRight = tp.x >= sp.x;
                const same = tp.x == sp.x;
                const x1 = same ? sp.x + CARD_W : toRight ? sp.x + CARD_W : sp.x;
                const x2 = same ? tp.x + CARD_W : toRight ? tp.x : tp.x + CARD_W;
                const y2 = tp.y + HEAD_H / 2;
                const dx = same ? 50 : (x2 - x1) / 2;
                paths += `<path d="M${x1},${y1} C${x1 + dx},${y1} ${
                    x2 - (same ? -50 : dx)
                },${y2} ${x2},${y2}" data-rel="${c.name}.${f.name}" fill="none" stroke="var(--studioAccent)" stroke-opacity=".6" stroke-width="1.4" marker-end="url(#erdarrow)"/>`;
                relCount++;
            });
        }
        const svg = t.div({ className: "studio-erd-lines" });
        svg.innerHTML =
            `<svg width="${width}" height="${height}" xmlns="http://www.w3.org/2000/svg"><defs><marker id="erdarrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z" fill="var(--studioAccent)"/></marker></defs>${paths}</svg>`;

        const canvas = t.div({ className: "studio-erd-canvas" }, svg, ...cards);
        canvas.style.width = width + "px";
        canvas.style.height = height + "px";
        stage.replaceChildren(canvas);
        setStatus(`${list.length} collections, ${relCount} relations`);
    }

    async function load() {
        setStatus("Loading...");
        try {
            state.collections = await app.pb.collections.getFullList({ requestKey: null });
            render();
        } catch (err) {
            setStatus("Load failed: " + (err?.response?.message || err?.message || err), "err");
        }
    }

    stage = t.div({ className: "studio-erd-stage" });
    statusEl = t.div({ className: "studio-settings-status" });

    const sys = t.input({
        type: "checkbox",
        name: "erd_system",
        className: "studio-switch",
        onchange: (e) => {
            state.showSystem = e.target.checked;
            render();
        },
    });

    return t.div(
        { className: "studio-section studio-schema-visualizer", onmount: () => load() },
        t.div(
            { className: "studio-toolbar" },
            t.h2({ className: "studio-heading" }, "Schema visualizer"),
            t.span({ className: "txt-hint" }, "System collections"),
            sys,
            t.button(
                {
                    type: "button",
                    className: "btn transparent studio-erd-refresh",
                    title: "Refresh",
                    onclick: () => load(),
                },
                t.i({ className: "ri-refresh-line", ariaHidden: true }),
            ),
            statusEl,
        ),
        stage,
    );
}
