// NovaBase Studio: private call rooms and membership.
export function callRooms() {
    const base = "/api/calls/admin";
    const request = (path, opts = {}) => app.pb.send(base + path, { requestKey: null, ...opts });
    const status = t.p({ className: "txt-hint", role: "status" }, "Checking media service…");
    const audit = t.div({ role: "status" });
    const showAudit = t.button({ type: "button", className: "btn" }, "View recent relay events");
    const deviceStatus = t.p({ className: "txt-hint", role: "status" });
    const relayNodes = t.ul({ className: "txt-hint", ariaLabel: "Relay route health" });
    const relayStatus = t.p({ className: "txt-hint", role: "status" });
    const roomStats = t.p({ className: "txt-hint", role: "status" }, "Choose a room to inspect active media.");
    const refresh = t.button({ type: "button", className: "btn" }, "Refresh status");
    const refreshRoom = t.button({ type: "button", className: "btn", disabled: true }, "Inspect room media");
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
    const protectedMedia = t.input({ type: "checkbox" });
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
        protectedMedia.checked = room?.requireE2EE === true;
        title.textContent = room ? "Edit room" : "Create a room";
        remove.disabled = !room || busy;
        feedback.textContent = "";
        roomStats.textContent = room
            ? "Select Inspect room media for a current snapshot."
            : "Choose a room to inspect active media.";
        refreshRoom.disabled = !room;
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
        for (const field of [id, name, members, protectedMedia]) field.disabled = next;
    }

    async function load() {
        const result = await request("/rooms");
        rooms = result;
        render();
    }

    function errorMessage(error, fallback) {
        return error?.response?.message || error?.message || fallback;
    }

    async function loadStatus() {
        refresh.disabled = true;
        try {
            const info = await request("/status");
            if (!info.enabled) {
                status.textContent =
                    "Media service is off. Set NOVABASE_CALLS=1 and restart the server. Room settings still save.";
                relayStatus.textContent = "No relay configured.";
                relayNodes.replaceChildren();
                deviceStatus.textContent = "";
                showAudit.disabled = true;
                return;
            }
            showAudit.disabled = false;
            const route = {
                edge_ready: "Authenticated relay and UDP probe passed",
                edge_unavailable: "Relay unavailable; no WebRTC endpoint is advertised",
                direct_configured: "Direct address configured; test reachability from remote devices",
                local_test: "Local-only test mode, never expose it to users",
                unconfigured: "No public route; only local signaling and any existing app fallback can work",
            }[info.routeState] || "Route is unknown";
            status.textContent = `Media service is on. ${route}. ${
                info.mediaAddress ? `Endpoint: ${info.mediaAddress}. ` : ""
            }${info.stats.sessions} participants in ${info.stats.activeRooms} active rooms. ${info.roomCapacity} participants per room. Personal Calls ${
                info.personalEnabled ? "enabled for designated auth collections" : "not enabled"
            }.`;
            const edge = info.stats.edge;
            if (info.stats.turnTLSWarnings?.length) {
                audit.replaceChildren(...info.stats.turnTLSWarnings.map(w => t.p({ className: "txt-hint" }, w)));
            }
            const guard = info.deviceGuard;
            const mode = {
                off: "Off",
                normal: "Normal",
                audio_only: "Audio only",
                protected: "Protecting device, new calls paused",
            };
            deviceStatus.textContent = guard
                ? `Device protection: ${mode[guard.mode] || "Unknown"}${
                    guard.reasons?.length
                        ? `, ${guard.reasons.map(reason => reason.replaceAll("_", " ")).join(", ")}`
                        : ""
                }. ${
                    guard.batteryTempC == null
                        ? "No verified battery temperature."
                        : `Battery ${guard.batteryTempC}°C, ${guard.batteryPercent}%.`
                }`
                : "";
            relayNodes.replaceChildren(...(info.relayRoutes || []).map((row) => {
                const state = row.selected ? "Selected" : row.healthy ? "Standby" : "Offline";
                return t.li(
                    {},
                    `${row.identity}${row.region ? ` (${row.region})` : ""}: ${state}, ${row.activeEndpoints}/${
                        row.capacity || "unknown"
                    } recent UDP endpoints.`,
                );
            }));
            relayStatus.textContent = edge
                ? `${edge.healthy ? "Healthy" : "Offline"} relay${
                    edge.region ? ` (${edge.region})` : ""
                }, ${edge.activeEndpoints}/${edge.capacity} recent UDP endpoints. ${info.stats.relayAllocations} TURN allocations.`
                : `No separate relay configured. ${info.stats.relayAllocations} TURN allocations.`;
        } catch (error) {
            status.textContent = errorMessage(error, "Could not read media status.");
        } finally {
            refresh.disabled = false;
        }
    }
    refresh.onclick = () => void loadStatus();
    showAudit.onclick = async () => {
        showAudit.disabled = true;
        try {
            const rows = await request("/relay-audit?limit=12");
            audit.replaceChildren(
                rows.length
                    ? t.ul(
                        { className: "txt-hint" },
                        ...rows.map(item =>
                            t.li(
                                {},
                                `${new Date(item.at * 1000).toLocaleString()} · ${item.kind.replaceAll("_", " ")}${
                                    item.node ? ` (${item.node})` : ""
                                }${item.generation ? ` / generation ${item.generation}` : ""}${
                                    item.kind === "turn_summary"
                                        ? ` / ${item.accepted || 0} allowed, ${item.rejected || 0} rejected, ${
                                            item.limited || 0
                                        } limited`
                                        : ""
                                }`,
                            )
                        ),
                    )
                    : t.p({ className: "txt-hint" }, "No relay events yet."),
            );
        } catch (error) {
            audit.textContent = errorMessage(error, "Could not read recent relay events.");
        } finally {
            showAudit.disabled = false;
        }
    };
    refreshRoom.onclick = async () => {
        const selected = currentId;
        if (!selected) return;
        refreshRoom.disabled = true;
        try {
            const info = await request(`/rooms/${encodeURIComponent(selected)}/stats`);
            if (currentId !== selected) return;
            const kinds = Object.entries(info.remoteCandidateTypes).map(([k, v]) => `${v} ${k}`).join(", ") || "none";
            const states = Object.entries(info.byState).map(([k, v]) => `${v} ${k}`).join(", ") || "none";
            roomStats.textContent =
                `${info.participants} participants, ${info.peerConnections} media connections (${states}). RTP: ${info.rtpPacketsReceived} received, ${info.rtpPacketsLost} lost. Peak reported jitter: ${
                    info.worstJitterMs.toFixed(1)
                } ms. Selected peer candidates: ${kinds}. Available outgoing: ${
                    info.availableOutgoingBitrate
                        ? `${Math.round(info.availableOutgoingBitrate / 1000)} kbps`
                        : "not reported"
                }.`;
        } catch (error) {
            if (currentId === selected) roomStats.textContent = errorMessage(error, "Could not read room media.");
        } finally {
            refreshRoom.disabled = !currentId;
        }
    };
    void loadStatus();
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
        t.label(
            { className: "studio-settings-field", style: "display:block;" },
            protectedMedia,
            " Require end-to-end-capable clients (two members)",
        ),
        t.p(
            { className: "txt-hint" },
            "Both members need fresh keys from a separate trusted provider. This setting does not distribute keys or report live encryption. Changing the mode ends active calls.",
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
        const body = {
            name: name.value.trim(),
            members: members.value.split(/\s+/).filter(Boolean),
            requireE2EE: protectedMedia.checked,
        };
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
            t.h3({}, "Relay nodes and transport health"),
            relayStatus,
            relayNodes,
            deviceStatus,
            showAudit,
            audit,
            t.div(
                { className: "flex gap-10" },
                refresh,
                t.a({ href: "/api/calls/client.mjs", download: "novabase-calls.mjs" }, "Download browser SDK"),
            ),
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
        t.section({ className: "studio-settings-card" }, title, form, t.h3({}, "Room media"), roomStats, refreshRoom),
    );
}
