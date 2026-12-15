# Product analytics

Privacy-friendly product analytics built into the binary: anonymous visitor ids (no cookies), no IP addresses stored, no third party. Events live in the primary SQLite database with a 90-day raw retention, and Studio shows daily visitors, top events and pages, ordered funnels, and weekly retention. It replaces a hosted tracker (Firebase Analytics, PostHog cloud) for apps already talking to NovaBase, at $0.

Open **Studio > Operate > Analytics**.

## Capturing events

The module at `/_/novabase/analytics.mjs` generates a random visitor id in `localStorage` and tracks page views automatically (including SPA navigations):

```js
import { novaBaseAnalytics } from '/_/novabase/analytics.mjs';
const analytics = novaBaseAnalytics(pb); // pass the SDK client to attach the signed-in user
analytics.track('signup.start', { plan: 'free' });
analytics.step('onboarding.done'); // tracked once per visitor
```

Or call the API directly: `POST /api/novabase/analytics/event`, no login required, rate limited to 60 events per minute per IP.

```json
{
  "event": "signup.start",
  "distinctId": "v-9f2c...",
  "url": "/signup",
  "props": {"plan": "free"}
}
```

Event names are 1-64 letters, digits, dots, underscores, colons or hyphens. `distinctId` is the anonymous visitor id (8-80 chars). `props` is any JSON object up to 4 KB. A valid app user token attaches the user id to the event; guests stay anonymous.

## Reading the data

All superuser-only:

- `GET /api/novabase/analytics/overview?days=14` returns per-day `events` and `visitors` (distinct ids), the top 10 events, the top 10 pages with view and visitor counts, and the total unique visitors in range.
- `POST /api/novabase/analytics/funnel` with `{"steps":["page.view","signup.start","signup.finish"],"days":30}` counts distinct visitors per step **in order**: a step only counts a visitor whose event happened after their first occurrence of the previous step. Returns per-step visitors, percent of the first step, and percent of the previous step. 2-4 steps.
- `GET /api/novabase/analytics/retention?weeks=8` buckets visitors by the week of their first event and shows how many returned in each following week.

A daily sweep deletes raw events older than 90 days; the aggregated queries always compute from raw events, so the sweep bounds every number shown.
