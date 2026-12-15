export function novaBaseAnonymousAuth(client) {
    const base = "/api/anonymous-auth";
    async function authenticate(path, body) {
        const result = await client.send(base + path, { method: "POST", body, requestKey: null });
        client.authStore.save(result.token, result.record);
        return result;
    }
    return {
        signIn: () => authenticate("/sign-in", {}),
        status: () => client.send(base + "/status", { requestKey: null }),
        requestUpgrade: (email) => client.send(base + "/upgrade/request", { method: "POST", body: { email }, requestKey: null }),
        confirmUpgrade: (code, password) => authenticate("/upgrade/confirm", { code, password }),
    };
}
