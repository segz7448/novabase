// First-party browser collector. Example:
// import { observeRealSpeed } from '/_/novabase/real-speed.mjs';
// observeRealSpeed({ stream: 'checkout', sampleRate: 0.1 });
let installed = false;

export function observeRealSpeed({ stream, sampleRate = 1 } = {}) {
    if (installed || typeof window === 'undefined' || !/^[a-z][a-z0-9-]{0,39}$/.test(stream || '') ||
        !Number.isFinite(sampleRate) || sampleRate <= 0 || sampleRate > 1 || Math.random() >= sampleRate ||
        navigator.globalPrivacyControl || navigator.doNotTrack === '1') return false;
    installed = true;

    function start() {
        if (document.visibilityState !== 'visible') return;
        const supported = globalThis.PerformanceObserver?.supportedEntryTypes || [];
        const observers = [];
        function watch(type, accept, options = {}) {
            if (!supported.includes(type)) return false;
            try {
                const consume = (entries) => { for (const entry of entries) accept(entry); };
                const observer = new PerformanceObserver((list) => consume(list.getEntries()));
                observer.observe({ type, buffered: true, ...options });
                observers.push(() => {
                    consume(observer.takeRecords());
                    observer.disconnect();
                });
                return true;
            } catch { return false; }
        }

        let lcp;
        const maxMs = 120000;
        watch('largest-contentful-paint', (e) => { lcp = Math.min(maxMs, Math.round(e.startTime)); });
        let cls = 0, session = 0, first = -Infinity, last = -Infinity;
        const observeCLS = watch('layout-shift', (e) => {
            if (e.hadRecentInput) return;
            const current = e.startTime;
            if (current - last < 1000 && current - first < 5000) session += e.value;
            else { session = e.value; first = current; }
            last = current;
            cls = Math.max(cls, session);
        });

        // Approximate INP using the longest event duration per interaction and
        // ignoring one outlier per 50 interactions when a count is available.
        // Keep only the ten worst interactions; collect no event names/targets.
        const worst = new Map();
        const ids = new Set();
        function interaction(e) {
            if (!e.interactionId) return;
            if (ids.size < 500) ids.add(e.interactionId);
            const d = Math.min(maxMs, Math.max(0, Math.round(e.duration)));
            if (worst.has(e.interactionId)) {
                worst.set(e.interactionId, Math.max(worst.get(e.interactionId), d));
            } else if (worst.size < 10) worst.set(e.interactionId, d);
            else {
                let shortest;
                for (const [id, val] of worst) if (shortest === undefined || val < worst.get(shortest)) shortest = id;
                if (d > worst.get(shortest)) { worst.delete(shortest); worst.set(e.interactionId, d); }
            }
        }
        watch('event', interaction, { durationThreshold: 16 });
        watch('first-input', interaction);

        let sent = false;
        function finish() {
            if (sent) return;
            sent = true;
            document.removeEventListener('visibilitychange', visibility);
            window.removeEventListener('pagehide', finish);
            for (const stop of observers) stop();
            const stats = { stream };
            const navigation = performance.getEntriesByType('navigation')[0];
            if (Number.isFinite(navigation?.responseStart) && navigation.responseStart > 0) {
                stats.ttfb = Math.min(maxMs, Math.round(navigation.responseStart));
            }
            if (lcp !== undefined) stats.lcp = lcp;
            if (observeCLS) stats.cls = Math.min(20000, Math.round(cls * 1000));
            if (worst.size) {
                const durations = [...worst.values()].sort((a, b) => b - a);
                const count = Math.max(ids.size, performance.interactionCount || 0);
                stats.inp = durations[Math.min(durations.length - 1, Math.floor(count / 50))];
            }
            if (Object.keys(stats).length > 1) {
                // Do not send referrer, cookies, auth, URL, identifiers, or
                // interaction elements. A document contributes at most once.
                const endpoint = '/api/novabase/real-speed/collect';
                fetch(endpoint, {
                    method: 'POST', body: JSON.stringify(stats), headers: { 'Content-Type': 'application/json' },
                    keepalive: true, mode: 'same-origin', credentials: 'omit', referrerPolicy: 'no-referrer',
                    redirect: 'error', cache: 'no-store',
                }).catch(() => {});
            }
        }
        function visibility() { if (document.visibilityState === 'hidden') finish(); }
        document.addEventListener('visibilitychange', visibility);
        window.addEventListener('pagehide', finish);
    }

    if (document.prerendering) document.addEventListener('prerenderingchange', start, { once: true });
    else start();
    return true;
}
