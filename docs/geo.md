# Geo fields and nearby search

NovaBase has a `geoPoint` field type for storing coordinates (set it as `{lat, lon}`) and a `geoDistance(lonA, latA, lonB, latB)` filter function for raw distance queries. On top of those, the geo plugin adds a nearby-search endpoint that answers the common case directly: which records are within a radius of a point, nearest first, with the distance in meters.

```
GET /api/geo/nearby/{collection}?field=loc&lat=37.7749&lon=-122.4194&radius=5000&limit=50
```

- `field` (required): name of a `geoPoint` field on the collection.
- `lat`, `lon` (required): the search center.
- `radius` (optional): meters, default 5000, capped at 500000.
- `limit` (optional): default 50, max 200.

The collection's list rule is enforced per caller exactly like the regular records list API: guests get only what the rule allows them to list, users get their own scope, superusers get everything. Records without a set point are skipped. Each returned record carries an extra `distance` prop in meters and items are sorted nearest-first.

## Client

The module at `/_/novabase/geo.mjs` wraps the endpoint:

```js
import { novaBaseGeo } from '/_/novabase/geo.mjs';

const geo = novaBaseGeo(pb);
const { items } = await geo.nearby('places', { field: 'loc', lat: 37.7749, lon: -122.4194, radius: 5000 });

// creating a record with a point
await pb.collection('places').create({ name: 'Cafe', loc: geo.point(37.77, -122.47) });
```

For ad-hoc distance filters anywhere a filter expression is accepted (list rules, `filter` params, live queries), use the built-in `geoDistance` function, which returns kilometres, e.g. `geoDistance(loc.lon, loc.lat, -122.4194, 37.7749) < 5`.

## Studio

Studio → Operate → Geo search runs a nearby search interactively: pick a collection and geo field, enter a coordinate (or use the browser location), set a radius, and inspect the nearest records with their distances.
