const assert = require("node:assert/strict");
const test = require("node:test");
const {home, flush, response} = require("./home.cjs");

const sessionsKey = "interim.multipart.v1";

function interrupted(id) {
    return {
        id, name: id + ".txt", size: 10, partSize: 10, partCount: 1,
        uploadToken: "upload-" + id, deleteToken: "delete-" + id,
        statusURL: "/" + id + "/status", partsURL: "/" + id + "/parts",
        completeURL: "/" + id + "/complete", abortURL: "/" + id + "/abort"
    };
}

function resume(ids, fetch) {
    const sessions = ids.map(interrupted);
    const storage = new Map([[sessionsKey, JSON.stringify(sessions)]]);
    const page = home({restricted: false, storage, fetch});
    page.get("file-input").files = sessions.map(({name, size}) => ({
        name, size, slice: () => ({})
    }));
    page.get("upload-button").click();
    return page;
}

test("canceling a resume ignores late status and leaves the saved session removed", async () => {
    let resolveStatus;
    const {get, storage, requests} = resume(["a"], url => {
        if (url === "/a/status") return new Promise(resolve => { resolveStatus = resolve; });
        if (url === "/a/abort") return response(204);
    });
    get("cancel-button").click();
    const row = get("upload-queue").children[0];
    assert.equal(row.children[2].children[0].textContent, "Canceled");
    resolveStatus(response(200, {state: "pending", mode: "multipart"}));
    await flush();
    assert.deepEqual(JSON.parse(storage.get(sessionsKey)), []);
    assert.deepEqual(requests.filter(r => r.url.startsWith("/a/")).map(r => r.url),
        ["/a/status", "/a/abort"]);
});

function completed(id) {
    return response(200, {file: {id, name: id + ".txt", size: 10, page_url: "/f/" + id}});
}

test("committed resume recovers link and delete token without sending parts", async () => {
    const {get, storage, requests} = resume(["a"], url => {
        if (url === "/a/status") return response(200, {state: "committed"});
        if (url === "/a/complete") return completed("a");
    });
    await flush();
    assert.deepEqual(requests.filter(r => r.url.startsWith("/a/")).map(r => r.url),
        ["/a/status", "/a/complete"]);
    assert.equal(get("upload-queue").children[0].children.at(-1).href, "/f/a");
    assert.equal(get("copy-links").disabled, false);
    assert.equal(JSON.parse(storage.get("interim.uploads.v1"))[0].deleteToken, "delete-a");
    assert.deepEqual(JSON.parse(storage.get(sessionsKey)), []);
});

test("throttled recovery preserves the session for retry", async () => {
    let attempts = 0;
    const {get, storage} = resume(["a"], url => {
        if (url === "/a/status") return response(200, {state: "committed"});
        if (url === "/a/complete") return ++attempts === 1 ? response(429) : completed("a");
    });
    await flush();
    assert.equal(JSON.parse(storage.get(sessionsKey))[0].id, "a");
    const retry = get("upload-queue").children[0].children[0].children[1];
    assert.equal(retry.hidden, false);
    retry.click();
    await flush();
    assert.equal(attempts, 2);
    assert.equal(JSON.parse(storage.get("interim.uploads.v1"))[0].id, "a");
});

test("finalization alone offers no cancel action", async () => {
    const {get} = resume(["a"], url => {
        if (url === "/a/status") return response(200, {state: "committed"});
    });
    await flush();
    assert.equal(get("cancel-button").disabled, true);
    assert.equal(get("upload-queue").children[0].children[0].children[2].hidden, true);
    get("cancel-button").click();
    assert.doesNotMatch(get("toast").textContent, /canceled/);
});

test("bulk cancel leaves finalization alone and never starts the backlog", async () => {
    const {get, requests} = resume(["a", "b", "c", "d", "e"], url => {
        if (url === "/a/status") return response(200, {state: "committed"});
    });
    await flush();
    assert.equal(get("cancel-button").disabled, false);
    get("cancel-button").click();
    await flush();
    assert.equal(get("toast").textContent, "4 uploads canceled");
    assert.equal(get("cancel-button").disabled, true);
    assert.equal(requests.some(r => r.url === "/a/abort"), false);
    assert.equal(requests.some(r => /^\/[cde]\/status$/.test(r.url)), false);
    assert.equal(requests.filter(r => r.url.endsWith("/abort")).length, 4);
});
