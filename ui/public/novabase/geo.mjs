// Geo client. Nearby search over a collection's geoPoint field:
// GET /api/geo/nearby/{collection}?field=..&lat=..&lon=..&radius=..&limit=..
// The collection's list rule applies on the server, so a caller only sees
// records they could list. Results arrive nearest-first with a "distance"
// prop in meters.
export function novaBaseGeo(client) {
    // nearby searches records whose geoPoint field sits within radius meters
    // of (lat, lon). Returns { items, count, field, lat, lon, radius }.
    async function nearby(collection, { field, lat, lon, radius, limit }) {
        const params = new URLSearchParams({ field, lat: String(lat), lon: String(lon) });
        if (radius != null) params.set("radius", String(radius));
        if (limit != null) params.set("limit", String(limit));
        return client.send(`/api/geo/nearby/${encodeURIComponent(collection)}?${params}`, {
            method: "GET",
            requestKey: null,
        });
    }

    // point builds a geoPoint value for record create/update.
    function point(lat, lon) {
        return { lat, lon };
    }

    return { nearby, point };
}
