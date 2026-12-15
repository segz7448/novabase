// Sessions client. Lists and revokes the caller's own server-side sessions.
// Every login is recorded server-side and the issued token carries the
// session id; revoking a session rejects its tokens on the next request.
export function novaBaseSessions(client) {
    // list returns the caller's sessions, newest first; the session backing
    // the current token has current: true.
    async function list() {
        return client.send("/api/sessions", { method: "GET", requestKey: null });
    }

    // revoke invalidates one of the caller's sessions by id.
    async function revoke(id) {
        return client.send(`/api/sessions/${encodeURIComponent(id)}`, { method: "DELETE", requestKey: null });
    }

    return { list, revoke };
}
