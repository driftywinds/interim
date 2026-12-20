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
