// Opt-in tester-only channel. Token is held in memory, never storage or URLs.
export function novaBaseDebugTelemetry(token, {baseURL = location.origin} = {}) {
    if (!/^[A-Za-z0-9]{48}$/.test(token)) throw new Error('Enter a NovaBase debug session token');
    const base = new URL(baseURL, location.origin);
    if (!['https:', 'http:'].includes(base.protocol) || base.username || base.password) throw new Error('Invalid NovaBase origin');
    return async (event) => {
        const response = await fetch(base.href.replace(/\/$/, '') + '/api/novabase/telemetry/debug', {
            method: 'POST', cache: 'no-store', redirect: 'error', credentials: 'omit',
            headers: {'Content-Type': 'application/json', 'X-NovaBase-Debug': token},
            body: JSON.stringify({event}),
        });
        if (!response.ok) throw new Error(`Debug event not accepted (${response.status})`);
    };
}
