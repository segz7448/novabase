/** NovaBase browser passkeys. Authentication tokens are returned, never persisted here. */
const allowed = /^[A-Za-z][A-Za-z0-9_]{0,99}$/;
export class PasskeyError extends Error {
    constructor(status, data) { super(data?.message ?? `Passkey request failed (${status})`); this.status = status; this.mfaId = data?.mfaId; }
}
export function novaBasePasskeys(collection, getToken = () => undefined) {
    if (!allowed.test(collection)) throw new Error('Choose an application auth collection');
    const base = `/api/novabase/passkeys/${encodeURIComponent(collection)}`;
    const support = () => Boolean(globalThis.isSecureContext && globalThis.PublicKeyCredential?.parseCreationOptionsFromJSON && globalThis.PublicKeyCredential?.parseRequestOptionsFromJSON);
    async function request(path, method, body, auth = false) {
        const headers = new Headers();
        if (body !== undefined) headers.set('Content-Type', 'application/json');
        if (auth) {
            const token = getToken();
            if (!token) throw new Error('Sign in to manage passkeys');
            headers.set('Authorization', token);
        }
        const response = await fetch(base + path, { method, headers, redirect: 'error', cache: 'no-store', credentials: 'omit', body: body === undefined ? undefined : JSON.stringify(body) });
        if (response.status === 204) return;
        const out = await response.json();
        if (!response.ok) throw new PasskeyError(response.status, out);
        return out;
    }
    return {
        supported: support,
        list: () => request('/credentials', 'GET', undefined, true),
        remove: (id, password) => request(`/credentials/${encodeURIComponent(id)}`, 'DELETE', { password }, true),
        async register(password, label) {
            if (!support()) throw new Error('Passkeys require a compatible browser in a secure context');
            const data = await request('/register/begin', 'POST', { password }, true);
            const credential = await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(data.options.publicKey) });
            if (!credential) throw new Error('Passkey registration was cancelled');
            return request('/register/finish', 'POST', { session: data.session, credential: credential.toJSON(), label }, true);
        },
        async login(mfaId) {
            if (!support()) throw new Error('Passkeys require a compatible browser in a secure context');
            const data = await request('/login/begin', 'POST', {});
            const credential = await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(data.options.publicKey) });
            if (!credential) throw new Error('Passkey sign-in was cancelled');
            return request('/login/finish', 'POST', { session: data.session, credential: credential.toJSON(), mfaId });
        },
    };
}
