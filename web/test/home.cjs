const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const script = new vm.Script(fs.readFileSync(path.join(__dirname, "../static/app.js"), "utf8"), {filename: "app.js"});
const template = fs.readFileSync(path.join(__dirname, "../templates/home.html"), "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));
const response = (status, body) => ({status, ok: status >= 200 && status < 300, json: async () => body});

// Only implement the DOM operations used by the uploader.
class Element {
    constructor(tag) {
        this.tagName = tag.toUpperCase();
        this.children = [];
        this.attributes = new Map();
        this.events = new Map();
        this.style = {};
        this.classList = {toggle() {}, add() {}, remove() {}};
        this.disabled = this.hidden = false;
        this.value = this.text = "";
    }
    set textContent(value) { this.children = []; this.text = value; }
    get textContent() { return this.text + this.children.map(child => child.textContent).join(""); }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    append(...children) { children.forEach(child => this.appendChild(child)); }
    appendChild(child) { this.children.push(child); child.parentNode = this; return child; }
    remove() { this.parentNode.children = this.parentNode.children.filter(child => child !== this); }
    addEventListener(type, fn) {
        if (!this.events.has(type)) this.events.set(type, []);
        this.events.get(type).push(fn);
    }
    dispatch(type) {
        for (const fn of this.events.get(type) || []) fn({target: this, preventDefault() {}});
    }
    click() { if (!this.disabled) this.dispatch("click"); }
}

function home({restricted = false, accepting = true, maxFileSize = 100, storage = new Map(), fetch, XMLHttpRequest} = {}) {
    const elements = new Map([["toast", new Element("div")]]);
    for (const [, tag, id] of template.matchAll(/<(\w+) [^>]*?\bid="([^"]+)"/g)) {
        elements.set(id, new Element(tag));
    }
    const get = id => elements.get(id);
    const app = get("upload-app");
    app.setAttribute("data-status-url", "/api/v1/status");
    app.setAttribute("data-upload-url", "/api/v1/uploads");
    app.setAttribute("data-key-info-url", "/api/v1/keys/me");
    app.setAttribute("data-max-file-size", maxFileSize);
    app.setAttribute("data-public-uploads", !restricted);
    app.setAttribute("data-accepting", accepting);
    for (const id of ["upload-auth-status", "upload-error", "upload-hash-error", "upload-queue"]) get(id).hidden = true;
    get("upload-gate").hidden = !restricted;
    get("cancel-button").disabled = get("copy-links").disabled = true;

    const requests = [];
    const clipboard = [];
    let poll;
    const window = {
        location: new URL("https://example.test/"),
        localStorage: {
            getItem: key => storage.get(key) ?? null,
            setItem: (key, value) => storage.set(key, value),
            removeItem: key => storage.delete(key)
        },
        confirm: () => true,
        addEventListener() {}, setTimeout() {}, clearTimeout() {},
        setInterval(fn) { poll = fn; }
    };
    script.runInNewContext({
        window, URL, XMLHttpRequest,
        navigator: {clipboard: {writeText: async text => clipboard.push(text)}},
        document: {
            querySelector: selector => get(selector.slice(1)) || null,
            querySelectorAll: () => [],
            createElement: tag => new Element(tag),
            addEventListener() {}
        },
        async fetch(url, options) {
            requests.push({url, options});
            const result = await fetch?.(url, options);
            if (result !== undefined) return result;
            if (url === "/api/v1/status") return response(200, {accepting_uploads: accepting});
            return new Promise(() => {}); // Leave other requests pending until a test supplies a response.
        }
    });
    return {get, requests, clipboard, storage, poll};
}

module.exports = {home, flush, response};
