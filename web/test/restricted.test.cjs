const test = require("node:test");
const assert = require("node:assert/strict");
const {home, flush, response} = require("./home.cjs");

const key = "interim.uploadHash.v1";
const saved = JSON.stringify({hash: "interim_example1", prefix: "ex"});

for (const restore of [false, true]) {
    for (const limit of [200, 50, 0]) {
        test((restore ? "saved" : "entered") + " hash uses effective limit " + limit, async () => {
            const {get, requests} = home({
                restricted: true,
                storage: new Map(restore ? [[key, saved]] : []),
                fetch: url => {
                    if (url === "/api/v1/keys/me") return response(200, {approved: true, max_file_size_bytes: limit});
                }
            });
            if (!restore) {
                get("upload-hash").value = "interim_example1";
                get("upload-hash-form").dispatch("submit");
            }
            await flush();
            get("file-input").files = [{name: "sample", size: limit === 50 ? 51 : 150}];
            get("upload-button").click();
            assert.equal(requests.some(r => r.url === "/api/v1/uploads"), limit !== 50);
            assert.ok(get("file-hint").textContent.includes(limit ? limit + " B" : "no per-file limit"));
            get("forget-upload-hash").click();
            assert.match(get("file-hint").textContent, /100 B/);
            assert.equal(get("upload-button").disabled, true);
        });
    }
}

for (const [name, result, keep] of [
    ["offline", () => Promise.reject(new Error("offline")), true],
    ["rate limited", () => response(429), true],
    ["server error", () => response(500), true],
    ["malformed", () => response(200, {}), true],
    ["invalid", () => response(401), false],
    ["unapproved", () => response(200, {approved: false}), false]
]) {
    test("saved hash validation stays locked when " + name, async () => {
        const {get, storage} = home({
            restricted: true,
            storage: new Map([[key, saved]]),
            fetch: url => url === "/api/v1/keys/me" ? result() : undefined
        });
        await flush();
        assert.equal(get("upload-button").disabled, true);
        assert.equal(get("upload-gate").hidden, false);
        assert.equal(get("upload-hash-error").hidden, false);
        assert.equal(storage.get(key), keep ? saved : undefined);
        assert.equal(get("upload-auth-status").hidden, !keep);
        if (keep) {
            assert.doesNotMatch(get("upload-auth-label").textContent, /unlocked/i);
            get("forget-upload-hash").click();
            assert.equal(storage.has(key), false);
        }
    });
}

function pendingRestore() {
    let resolve;
    const pending = new Promise(done => { resolve = done; });
    const page = home({
        restricted: true,
        storage: new Map([[key, saved]]),
        fetch: url => url === "/api/v1/keys/me" ? pending : undefined
    });
    return {...page, resolve};
}

test("saved hash is only shown as unlocked after verification", async () => {
    const {get, resolve} = pendingRestore();
    assert.match(get("upload-auth-label").textContent, /checking/i);
    assert.equal(get("upload-button").disabled, true);
    resolve(response(200, {approved: true}));
    await flush();
    assert.match(get("upload-auth-label").textContent, /unlocked/i);
    assert.equal(get("upload-button").disabled, false);
});

for (const status of [200, 401, 503]) {
    test("forget ignores delayed validation status " + status, async () => {
        const {get, storage, resolve} = pendingRestore();
        get("forget-upload-hash").click();
        resolve(response(status, {approved: true}));
        await flush();
        assert.equal(storage.has(key), false);
        assert.equal(get("upload-button").disabled, true);
        assert.equal(get("upload-auth-status").hidden, true);
        assert.equal(get("upload-gate").hidden, false);
        assert.equal(get("upload-hash-error").hidden, true);
    });
}
