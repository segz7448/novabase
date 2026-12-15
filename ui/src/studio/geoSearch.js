// NovaBase Studio: Geo search screen. Run a nearby search over a
// collection's geoPoint field and inspect distances.

export function geoSearch() {
    const collection = t.select({ className: "studio-input", ariaLabel: "Collection" });
    const field = t.select({ className: "studio-input", ariaLabel: "Geo field" });
    const lat = t.input({ className: "studio-input", ariaLabel: "Latitude", placeholder: "37.7749" });
    const lon = t.input({ className: "studio-input", ariaLabel: "Longitude", placeholder: "-122.4194" });
    const radius = t.input({ className: "studio-input", ariaLabel: "Radius (m)", placeholder: "5000" });
    const run = t.button({ type: "button", className: "btn btn-primary" }, "Search nearby");
    const useMap = t.button({ type: "button", className: "btn transparent" }, "Use my location");
    const status = t.p({ role: "status" });
    const resultsWrap = t.div({});

    function renderResults(data) {
        resultsWrap.textContent = "";
        const items = data.items || [];
        if (!items.length) {
            resultsWrap.append(t.p({ className: "txt-hint" }, "No records inside the radius."));
            return;
        }
        resultsWrap.append(
            t.div(
                { className: "nb-table-wrap" },
                t.table(
                    { className: "nb-table" },
                    t.thead({}, t.tr({}, t.th({}, "Distance"), t.th({}, "Record"))),
                    t.tbody(
                        {},
                        ...items.map((r) =>
                            t.tr(
                                {},
                                t.td(
                                    {},
                                    r.distance >= 1000
                                        ? (r.distance / 1000).toFixed(2) + " km"
                                        : Math.round(r.distance) + " m",
                                ),
                                t.td({}, JSON.stringify(r).slice(0, 110)),
                            )
                        ),
                    ),
                ),
            ),
        );
    }

    function refreshFields() {
        field.textContent = "";
        const col = (geoSearch.collections || []).find((c) => c.name == collection.value);
        const geoFields = (col?.fields || col?.schema || []).filter((f) => f.type == "geoPoint");
        for (const f of geoFields) {
            field.append(t.option({ value: f.name }, f.name));
        }
        if (!geoFields.length) {
            field.append(t.option({ value: "" }, "(no geoPoint fields)"));
        }
    }

    run.onclick = async () => {
        run.disabled = true;
        status.textContent = "";
        try {
            const params = new URLSearchParams({
                field: field.value,
                lat: lat.value.trim(),
                lon: lon.value.trim(),
            });
            if (radius.value.trim()) params.set("radius", radius.value.trim());
            const data = await app.pb.send(`/api/geo/nearby/${encodeURIComponent(collection.value)}?${params}`, {
                requestKey: null,
            });
            renderResults(data);
            status.textContent = `${data.count} record(s) within ${data.radius} m.`;
        } catch (err) {
            status.textContent = err?.response?.message || err?.message || "Search failed.";
        } finally {
            run.disabled = false;
        }
    };

    useMap.onclick = () => {
        if (!navigator.geolocation) {
            status.textContent = "Geolocation is not available in this browser.";
            return;
        }
        navigator.geolocation.getCurrentPosition(
            (pos) => {
                lat.value = pos.coords.latitude.toFixed(6);
                lon.value = pos.coords.longitude.toFixed(6);
            },
            () => {
                status.textContent = "Could not read the browser location.";
            },
        );
    };

    collection.onchange = refreshFields;

    (async () => {
        try {
            const r = await app.pb.send("/api/collections?perPage=200", { requestKey: null });
            geoSearch.collections = (r.items || []).filter((c) => c.type == "base" && !c.system);
            for (const c of geoSearch.collections) {
                collection.append(t.option({ value: c.name }, c.name));
            }
            refreshFields();
        } catch (err) { /* the selects stay empty */ }
    })();

    return t.div(
        {},
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Nearby search"),
            t.p(
                { className: "txt-hint" },
                "Find records whose geoPoint field sits within a radius of a coordinate, nearest-first with the distance in meters. The collection list rule applies per caller. Endpoint: GET /api/geo/nearby/{collection}?field=..&lat=..&lon=..&radius=... Module: /_/novabase/geo.mjs.",
            ),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Collection"), collection),
            t.label({ style: "display:grid;gap:.25rem;margin:.45rem 0;" }, t.span({}, "Geo field"), field),
            t.div(
                { style: "display:grid;grid-template-columns:1fr 1fr 1fr;gap:.5rem;" },
                t.label({ style: "display:grid;gap:.25rem;" }, t.span({}, "Latitude"), lat),
                t.label({ style: "display:grid;gap:.25rem;" }, t.span({}, "Longitude"), lon),
                t.label({ style: "display:grid;gap:.25rem;" }, t.span({}, "Radius (m)"), radius),
            ),
            t.div({ style: "display:flex;gap:.5rem;margin-top:.45rem;" }, run, useMap),
            status,
        ),
        t.section({ className: "studio-settings-card" }, t.h3({}, "Results"), resultsWrap),
    );
}
