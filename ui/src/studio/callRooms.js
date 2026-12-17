// NovaBase Studio: private call rooms and membership.
export function callRooms() {
    const base = "/api/calls/admin";
    const request = (path, opts = {}) => app.pb.send(base + path, { requestKey: null, ...opts });
    const status = t.p({ className: "txt-hint", role: "status" }, "Checking media service…");
    const feedback = t.p({ role: "status" });
    const roomList = t.div({});
    const id = t.input({
        className: "studio-input",
        required: true,
        pattern: "[a-z0-9][a-z0-9_\\-]{0,63}",
        maxLength: 64,
        placeholder: "customer-support",
        ariaLabel: "Room ID",
    });
    const name = t.input({
        className: "studio-input",
        required: true,
        maxLength: 80,
        placeholder: "Customer support",
        ariaLabel: "Room name",
    });
    const members = t.textarea({
        className: "studio-input",
        rows: 5,
        style: "height:6rem;resize:vertical;",
        placeholder: "collectionId:recordId",
        ariaLabel: "Member identities",
    });
    const title = t.h3({}, "Create a room");
    const save = t.button({ type: "submit", className: "btn btn-primary" }, "Save room");
    const add = t.button({ type: "button", className: "btn" }, "New room");
    const remove = t.button({ type: "button", className: "btn", disabled: true }, "Delete room");
    let busy = false;
    let currentId = null;
    let rooms = [];

    function pick(room) {
        currentId = room?.id || null;
        id.value = currentId || "";
        id.readOnly = !!room;
        name.value = room?.name || "";
        members.value = (room?.members || []).join("\n");
        title.textContent = room ? "Edit room" : "Create a room";
        remove.disabled = !room || busy;
        feedback.textContent = "";
    }

    function render() {
        if (!rooms.length) {
            roomList.replaceChildren(t.p({ className: "txt-hint" }, "No call rooms yet."));
            return;
        }
        roomList.replaceChildren(t.div(
            { className: "nb-table-wrap" },
            t.table(
                { className: "nb-table" },
                t.thead({}, t.tr({}, t.th({}, "Room"), t.th({}, "Room ID"), t.th({}, "Members"), t.th({}, ""))),
                t.tbody(
                    {},
                    ...rooms.map((room) => {
                        const edit = t.button({
                            type: "button",
                            className: "btn btn-sm transparent",
                            ariaLabel: `Edit ${room.name}`,
                        }, "Edit");
                        edit.onclick = () => {
                            if (!busy) {
                                pick(room);
                                name.focus();
                            }
                        };
                        return t.tr(
                            {},
                            t.td({}, room.name),
                            t.td({}, room.id),
                            t.td({}, String(room.members?.length ?? 0)),
                            t.td({}, edit),
                        );
                    }),
                ),
            ),
        ));
    }

    function updateBusy(next) {
        busy = next;
        save.disabled = next;
        add.disabled = next;
        remove.disabled = next || !currentId;
        for (const field of [id, name, members]) field.disabled = next;
    }

    async function load() {
        const result = await request("/rooms");
        rooms = result;
        render();
    }

    function errorMessage(error, fallback) {
        return error?.response?.message || error?.message || fallback;
    }

    void request("/status").then((info) => {
        status.textContent = info.enabled
            ? `Media service is on. ${info.roomCapacity} participants per room. Media address: ${info.mediaAddress}. ${info.stats.sessions} participants in ${info.stats.activeRooms} active rooms. ${info.stats.relayAllocations} relay connections.`
            : "Media service is off. Room settings still save. Set NOVABASE_CALLS=1 on the server and restart it to enable calls.";
    }).catch((error) => {
        status.textContent = errorMessage(error, "Could not read media status.");
    });
    void load().catch((error) => {
        roomList.textContent = errorMessage(error, "Could not load call rooms.");
    });

    const form = t.form(
        {},
        t.label(
            { className: "studio-settings-field", style: "display:block;" },
            t.span({ className: "studio-settings-label" }, "Room ID"),
            id,
        ),
        t.label(
            { className: "studio-settings-field", style: "display:block;" },
            t.span({ className: "studio-settings-label" }, "Room name"),
            name,
        ),
        t.label(
            { className: "studio-settings-field", style: "display:block;" },
            t.span({ className: "studio-settings-label" }, "Members"),
            members,
        ),
        t.p(
            { className: "txt-hint" },
            "Use one collection ID and record ID pair per line. Only invited accounts can join. Removing a member ends their active calls in this room.",
        ),
        t.div({ className: "flex gap-10" }, save, remove),
        feedback,
    );
    form.onsubmit = async (event) => {
        event.preventDefault();
        if (busy) return;
        const key = id.value.trim();
        if (!currentId && rooms.some((room) => room.id === key)) {
            feedback.textContent = "That room ID already exists. Choose Edit to make changes.";
            return;
        }
        const body = { name: name.value.trim(), members: members.value.split(/\s+/).filter(Boolean) };
        updateBusy(true);
        try {
            const room = await request("/rooms/" + encodeURIComponent(key), { method: "PUT", body });
            pick(room);
            rooms = rooms.filter((item) => item.id !== room.id).concat([room]).sort((a, b) =>
                a.name.localeCompare(b.name)
            );
            render();
            feedback.textContent = "Room saved.";
        } catch (error) {
            feedback.textContent = errorMessage(error, "Could not save the room.");
        } finally {
            updateBusy(false);
        }
    };
    add.onclick = () => {
        pick(null);
        id.focus();
    };
    remove.onclick = async () => {
        if (busy || !currentId || !window.confirm(`Delete ${name.value || currentId} and end its active calls?`)) {
            return;
        }
        const removed = currentId;
        updateBusy(true);
        try {
            await request("/rooms/" + encodeURIComponent(removed), { method: "DELETE" });
            pick(null);
            rooms = rooms.filter((room) => room.id !== removed);
            render();
            feedback.textContent = "Room deleted.";
        } catch (error) {
            feedback.textContent = errorMessage(error, "Could not delete the room.");
        } finally {
            updateBusy(false);
        }
    };

    return t.div(
        { className: "studio-settings-body" },
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Service status"),
            status,
            t.a({ href: "/api/calls/client.mjs", download: "novabase-calls.mjs" }, "Download browser SDK"),
        ),
        t.section(
            { className: "studio-settings-card" },
            t.h3({}, "Rooms"),
            t.p(
                { className: "txt-hint" },
                "Create private voice and video rooms. Share the room ID with invited users in your app.",
            ),
            add,
            t.div({ style: "margin-top:.75rem;" }, roomList),
        ),
        t.section({ className: "studio-settings-card" }, title, form),
    );
}
