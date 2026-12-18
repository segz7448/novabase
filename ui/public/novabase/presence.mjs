// Scoped room presence and short server-owned leases. The app decides whether
// it is safe to continue editing when a lease is lost or not yet renewed.
export function novaBasePresence(client, room) {
    if (!/^[a-zA-Z0-9_.:-]{1,64}$/.test(room)) throw new Error('Invalid presence room');
    const base = '/api/novabase/presence';
    const path = base + '/' + encodeURIComponent(room);
    const send = (path, method = 'GET', body) => client.send(path, {method, body, requestKey: null});
    const watchRoom = (fn) => client.realtime.subscribe('novabase/presence/' + room, fn);
    async function hold(kind, resource, {onLost} = {}) {
        if (!['lock','typing'].includes(kind) || !/^[a-zA-Z0-9_.:-]{1,64}$/.test(resource)) throw new Error('Invalid lease');
        const token = client.authStore.token;
        const closeTopic = await watchRoom(()=>{});
        const id = client.realtime.clientId;
        let active = true, timer, inFlight, stopAuth;
        const payload = {clientId:id, kind, resource};
        const close = async ({release = true} = {}) => {
            if (!active) return;
            active = false;
            clearInterval(timer);
            stopAuth?.();
            try {
                await inFlight?.catch(()=>{});
                if (release && token === client.authStore.token && id === client.realtime.clientId) {
                    await send(path+'/leases','PUT',{...payload,release:true});
                }
            } finally {await closeTopic();}
        };
        let expiresMs = 0;
        const renew = async () => {
            if (inFlight || !active) return;
            if (token !== client.authStore.token || id !== client.realtime.clientId) throw new Error('Presence connection changed');
            inFlight = send(path+'/leases','PUT',payload);
            try {
                const {expiresMs:until} = await inFlight;
                expiresMs = until;
            } finally {inFlight=undefined;}
        };
        try {await renew();} catch (error) {await close({release:false}).catch(()=>{});throw error;}
        stopAuth = client.authStore.onChange(() => {
            if (token !== client.authStore.token) {
                void close({release:false}).catch(()=>{});
                onLost?.(new Error('Presence account changed'));
            }
        });
        timer=setInterval(()=>void renew().catch(async error=>{await close({release:false}).catch(()=>{});onLost?.(error);}),10000);
        return {expires:()=>expiresMs, release:()=>close()};
    }
    return {
        watchRoom, hold, roster:()=>send(path),
        setLastSeen:(enabled)=>send(base+'/last-seen','PUT',{enabled:!!enabled}),
        lastSeen:(collection,id)=>send(path+'/last-seen/'+encodeURIComponent(collection)+'/'+encodeURIComponent(id)),
        leases:(kind,resource)=>send(path+'/leases/'+encodeURIComponent(kind)+'/'+encodeURIComponent(resource)),
    };
}
