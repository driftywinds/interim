const test = require("node:test");
const assert = require("node:assert/strict");
const {home, flush, response} = require("./home.cjs");

test("capacity polling uses one warning and preserves selection errors", async () => {
    let accepting = true;
    const {get, poll} = home({fetch: () => response(200, {accepting_uploads: accepting})});
    await flush();
    get("upload-button").click();
    const error = get("upload-error").textContent;
    assert.match(error, /Choose/);
    for (accepting of [false, false, true]) {
        await poll();
        assert.equal(get("storage-full").hidden, accepting);
        assert.equal(get("upload-button").disabled, !accepting);
        assert.equal(get("upload-error").textContent, error);
    }
    assert.equal(home({accepting: false}).get("upload-error").hidden, true);
});

test("mixed selections report every rejected file and start the rest", () => {
    const {get, requests} = home();
    get("file-input").files = [
        {name: "empty", size: 0}, {name: "valid", size: 100}, {name: "large", size: 101}
    ];
    get("upload-button").click();
    assert.match(get("upload-error").textContent, /"empty" is empty/);
    assert.match(get("upload-error").textContent, /"large" is larger/);
    const uploads = requests.filter(r => r.url === "/api/v1/uploads");
    assert.deepEqual(uploads.map(r => JSON.parse(r.options.body).name), ["valid"]);
    get("file-input").files = [{name: "another", size: 1}];
    get("upload-button").click();
    assert.equal(get("upload-error").hidden, true);
});
