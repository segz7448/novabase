import NovaBase, { BaseAuthStore, isTokenExpired } from "novabase";

const LOGIN_PATH = "#/login";
const LEGACY_FILE_TOKEN_KEY = "pbLastFileToken";

const currentPath = window.location.pathname.endsWith("/")
    ? window.location.pathname.substring(0, window.location.pathname.length - 1)
    : window.location.pathname;

// Discard credentials persisted by older Studio builds, without restoring them.
try {
    window.localStorage.removeItem("__pb_superusers__" + currentPath);
    window.localStorage.removeItem(LEGACY_FILE_TOKEN_KEY);
} catch {
    // The secure in-memory store also works when browser storage is blocked.
}

window.app = window.app || {};
window.app.pb = new NovaBase(
    import.meta.env.PB_BACKEND_URL,
    // Studio credentials live only in this page; reload requires sign-in.
    new BaseAuthStore(),
);

// add UI specific header to all requests
app.pb.beforeSend = function(url, options) {
    options.headers["x-request-source"] = "pbui";
    return { url, options };
};

app.store.superuser = app.pb.authStore.record;
app.pb.authStore.onChange((_, record) => {
    if (!record && window.location.hash != LOGIN_PATH) {
        app.modals.close();
        window.location.hash = LOGIN_PATH;
    }

    app.store.superuser = record;
});

// load initial store data
app.pb.authStore.onChange((_, record) => {
    if (record?.id) {
        app.store.loadCollections();
        app.store.loadSettings();
        app.store.loadOAuth2Providers();
    }
});

// Modify the default RecordService to fire global events on record
// create, update, delete without relying on the realtime service
// -------------------------------------------------------------------

const originalRecordService = app.pb.collection;
app.pb.collection = function(idOrName) {
    const service = originalRecordService.call(this, idOrName);

    bindRecordServiceEvents(service);

    return service;
};

function bindRecordServiceEvents(service) {
    if (service.__customUIEvents) {
        return;
    }

    service.__customUIEvents = true;

    const originalCreate = service.create;
    service.create = function() {
        return originalCreate.apply(service, arguments).then((r) => {
            setTimeout(() => {
                document.dispatchEvent(new CustomEvent("record:create", { detail: r }));
                document.dispatchEvent(new CustomEvent("record:save", { detail: r }));
            }, 0);
            return r;
        });
    };

    const originalUpdate = service.update;
    service.update = function() {
        return originalUpdate.apply(service, arguments).then((r) => {
            setTimeout(() => {
                document.dispatchEvent(new CustomEvent("record:update", { detail: r }));
                document.dispatchEvent(new CustomEvent("record:save", { detail: r }));
            }, 0);
            return r;
        });
    };

    const originalDelete = service.delete;
    service.delete = function() {
        return originalDelete.apply(service, arguments).then((r) => {
            const minimalRecord = {
                id: arguments[0],
                collectionId: service.collectionIdOrName,
                collectionName: service.collectionIdOrName,
            };
            setTimeout(() => {
                document.dispatchEvent(new CustomEvent("record:delete", { detail: minimalRecord }));
            }, 0);

            return r;
        });
    };
}

// File token helpers
// -------------------------------------------------------------------

let fileToken;
let fileTokenPending;
let fileTokenOwner = "";
let fileTokenEpoch = 0;

app.pb.authStore.onChange((_, record) => {
    const owner = record?.id || "";
    if (!owner || fileTokenOwner !== owner) {
        fileTokenOwner = owner;
        ++fileTokenEpoch;
        fileToken = undefined;
        fileTokenPending = undefined;
    }
});

/** Return a short-lived superuser file token, cached only in this page. */
window.app.getFileToken = async function(optCollectionIdORName = "") {
    const collection = optCollectionIdORName
        && app.store.collections?.find((c) => c.id == optCollectionIdORName || c.name == optCollectionIdORName);
    if (collection && !collection.fields?.some((f) => f.type === "file" && f.protected)) {
        return;
    }
    if (!app.pb.authStore.isValid || !fileTokenOwner) {
        return;
    }
    if (fileToken && !isTokenExpired(fileToken, 60)) {
        return fileToken;
    }
    if (!fileTokenPending) {
        const epoch = fileTokenEpoch;
        fileTokenPending = app.pb.files.getToken().then((token) => {
            if (epoch === fileTokenEpoch && app.pb.authStore.isValid) {
                fileToken = token;
                return token;
            }
        }).finally(() => {
            if (epoch === fileTokenEpoch) {
                fileTokenPending = undefined;
            }
        });
    }
    return fileTokenPending;
};

/**
 * Generic API error handler that loads the response error into the app store
 * with the option to show a generic toast message.
 *
 * Example:
 *
 * ```js
 * try {
 *     await app.pb.collection("example").getFullList()
 * } catch (err) {
 *     if (!err?.isAbort) {
 *         app.checkApiError(err)
 *     }
 * }
 * ```
 *
 * @param {Error}   err
 * @param {boolean} [showToast]
 */
window.app.checkApiError = function(err, showToast = true) {
    if (!err || !(err instanceof Error) || err.isAbort) {
        console.warn("checkApiError - unexpected error type:", err);
        return;
    }

    const statusCode = err?.status << 0;
    const response = err?.response || {};

    // add toast error notification
    let msg = showToast && (response.message || err.message || "Something went wrong!");
    if (msg) {
        app.toasts.error(msg);
    }

    // unknown client-side error
    if (statusCode == 0) {
        console.log(err);
    }

    // populate form field errors
    if (!app.utils.isEmpty(response.data)) {
        app.store.errors = response.data;
    }

    // unauthorized
    if (statusCode === 401 && window.location.hash != LOGIN_PATH) {
        app.pb.cancelAllRequests();
        return app.pb.authStore.clear();
    }
};
