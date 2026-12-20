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
