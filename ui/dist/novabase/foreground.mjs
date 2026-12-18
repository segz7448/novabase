// App-controlled foreground campaign rendering. No permission prompt, inbox,
// background delivery, third-party provider, or executable campaign content.
export function novaBaseForeground(client, { optedOut = () => false } = {}) {
    const base = '/api/novabase/foreground';
    let disabled = false;
    const visible = () => !disabled && !optedOut() && document.visibilityState === 'visible';
    const post = (path, body, method = 'POST') => client.send(base + path, {method, body, requestKey: null, keepalive:true});
    return {
        async setOptOut(optOut) {
            if (optOut) disabled = true;
            await post('/opt-out', {optOut: !!optOut}, 'PUT');
            disabled = !!optOut;
        },
        async event(event, {id = crypto.randomUUID(), render} = {}) {
            if (!visible() || !client.authStore.isValid) return null;
            const token = client.authStore.token;
            const {message} = await post('/event', {event, id});
            if (!message || !visible() || client.authStore.token !== token) return null;
            if (typeof render !== 'function') return message;
            const acknowledge = (kind) => client.authStore.token === token && post('/receipt/' + message.receipt, {kind});
            const mount = render(message.content, () => acknowledge('click'));
            if (mount !== false && visible()) await acknowledge('impression');
            return message;
        },
    };
}

export function mountForegroundCard(root, content, clicked) {
    const card = document.createElement('aside');
    card.className = 'novabase-foreground-' + (content.style === 'card' ? 'card' : 'banner');
    card.setAttribute('role', 'status');
    const title = document.createElement('strong'), text = document.createElement('p');
    title.textContent = content.title;
    text.textContent = content.body;
    card.append(title, text);
    if (content.link) {
        const target = new URL(content.link, location.origin);
        if (target.protocol === 'https:' || target.origin === location.origin) {
            const action = document.createElement('a');
            action.textContent = 'Learn more';
            action.href = target.href;
            action.onclick = () => { void clicked(); };
            card.append(action);
        }
    }
    const dismiss = document.createElement('button');
    dismiss.type = 'button';
    dismiss.textContent = 'Dismiss';
    dismiss.onclick = () => card.remove();
    card.append(dismiss);
    root.replaceChildren(card);
    return card;
}
