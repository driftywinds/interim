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

test("picker describes the limit and each file has named controls and progress", async () => {
    const template = require("node:fs").readFileSync(require("node:path").join(__dirname, "../templates/home.html"), "utf8");
    const picker = template.match(/<input [^>]*id="file-input"[^>]*>/)[0];
    assert.match(picker, /aria-label="Choose files"/);
    assert.match(picker, /aria-describedby="file-hint"/);
    assert.match(template, /id="file-hint"/);

    const listeners = [];
    class Transfer {
        upload = {addEventListener: (_, fn) => listeners.push(fn)};
        open() {}
        addEventListener() {}
        send() {}
    }
    const {get} = home({
        XMLHttpRequest: Transfer,
        fetch: url => url === "/api/v1/uploads" ? response(200, {url: "/put", upload_token: "test"}) : undefined
    });
    const files = [{name: "one", size: 10}, {name: "two", size: 20}];
    get("file-input").files = files;
    get("upload-button").click();
    await flush();
    for (const [i, file] of files.entries()) {
        const [head, progress, stats] = get("upload-queue").children[i].children;
        for (const button of head.children.slice(1)) {
            assert.equal(button.getAttribute("aria-label"), button.textContent + " " + file.name);
        }
        assert.equal(progress.getAttribute("role"), "progressbar");
        assert.equal(progress.getAttribute("aria-label"), "Upload " + file.name);
        assert.equal(progress.getAttribute("aria-valuenow"), "0");
        for (const [loaded, expected] of [[1, "33"], [4, "100"]]) {
            listeners[i]({loaded, total: 3, lengthComputable: true});
            assert.equal(progress.getAttribute("aria-valuenow"), expected);
            assert.equal(stats.children[1].textContent, expected + "%");
        }
    }
});
