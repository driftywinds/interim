import assert from "node:assert/strict";
import test from "node:test";

import worker, {
    contentDisposition,
    objectURL,
    validObjectKey,
    verifyToken,
} from "../src/index.js";

const SECRET = "unit-test-secret-that-is-at-least-32-characters";

function base64URL(bytes) {
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function signedToken(claims, secret = SECRET) {
    const body = new TextEncoder().encode(JSON.stringify(claims));
    const key = await crypto.subtle.importKey(
        "raw",
        new TextEncoder().encode(secret),
        { name: "HMAC", hash: "SHA-256" },
        false,
        ["sign"],
    );
    const signature = new Uint8Array(await crypto.subtle.sign("HMAC", key, body));
    return `v1.${base64URL(body)}.${base64URL(signature)}`;
}

test("verifyToken accepts a correctly signed payload", async () => {
    const token = await signedToken({ v: 1, k: "files/object-id", n: "report.pdf", e: 2000000000 });
    const claims = await verifyToken(token, { DOWNLOAD_TOKEN_SECRET: SECRET });
    assert.equal(claims.k, "files/object-id");
    assert.equal(claims.n, "report.pdf");
    assert.equal(claims.e, 2000000000);
});

test("verifyToken rejects a tampered body and a wrong secret", async () => {
    const token = await signedToken({ v: 1, k: "files/object-id", n: "report.pdf", e: 2000000000 });
    const [version, body, signature] = token.split(".");
    const tamperedBody = base64URL(new TextEncoder().encode(JSON.stringify({
        v: 1, k: "files/other-object", n: "report.pdf", e: 2000000000,
    })));
    await assert.rejects(verifyToken(`${version}.${tamperedBody}.${signature}`, {
        DOWNLOAD_TOKEN_SECRET: SECRET,
    }));
    await assert.rejects(verifyToken(token, {
        DOWNLOAD_TOKEN_SECRET: "a-different-secret-that-is-also-32-chars",
    }));
});

test("verifyToken rejects malformed tokens and a short secret", async () => {
    const env = { DOWNLOAD_TOKEN_SECRET: SECRET };
    await assert.rejects(verifyToken("not-a-token", env));
    await assert.rejects(verifyToken("v2.e30.e30", env));
    await assert.rejects(verifyToken("v1.e30.e30", { DOWNLOAD_TOKEN_SECRET: "too-short" }));
    await assert.rejects(verifyToken("v1.e30.e30", {}));
});

test("validObjectKey accepts ordinary keys and rejects traversal", () => {
    assert.equal(validObjectKey("files/objects/abc"), true);
    assert.equal(validObjectKey("files/../secret"), false);
    assert.equal(validObjectKey("files//abc"), false);
    assert.equal(validObjectKey("files/abc\\def"), false);
    assert.equal(validObjectKey("files/abc\u0000def"), false);
    assert.equal(validObjectKey("files/./abc"), false);
});

test("objectURL requires HTTPS and encodes each key segment", () => {
    const url = objectURL({
        B2_ENDPOINT: "https://s3.us-west-004.backblazeb2.com/",
        B2_BUCKET: "interim",
    }, "files/objects/a b/c+d");
    assert.equal(url, "https://s3.us-west-004.backblazeb2.com/interim/files/objects/a%20b/c%2Bd");
    assert.throws(() => objectURL({
        B2_ENDPOINT: "http://s3.us-west-004.backblazeb2.com",
        B2_BUCKET: "interim",
    }, "files/object"));
    assert.throws(() => objectURL({ B2_ENDPOINT: "https://s3.example.com" }, "files/object"));
});

test("contentDisposition escapes a fallback name and encodes UTF-8", () => {
    const header = contentDisposition("café \"report\".pdf");
    assert.match(header, /^attachment; filename="caf_ _report_.pdf"; filename\*=UTF-8''caf%C3%A9%20%22report%22\.pdf$/);
});

test("Worker downloads force octet-stream and a sandbox CSP", async () => {
    const token = await signedToken({ v: 1, k: "files/object-id", n: "report.html", e: 2000000000 });
    const env = {
        DOWNLOAD_TOKEN_SECRET: SECRET,
        B2_KEY_PREFIX: "files/",
        B2_ENDPOINT: "https://s3.example.test",
        B2_BUCKET: "interim",
        B2_ACCESS_KEY_ID: "access",
        B2_SECRET_ACCESS_KEY: "secret",
        B2_REGION: "us-east-1",
    };
    const originalFetch = globalThis.fetch;
    globalThis.fetch = async () => new Response("active bytes", {
        status: 200,
        headers: { "content-type": "text/html", "content-length": "12" },
    });
    try {
        const response = await worker.fetch(new Request(`https://dl.example.test/d/${token}`), env);
        assert.equal(response.status, 200);
        assert.equal(response.headers.get("content-type"), "application/octet-stream");
        assert.equal(response.headers.get("content-security-policy"), "sandbox; default-src 'none'");
        assert.equal(response.headers.get("x-content-type-options"), "nosniff");
        assert.equal(await response.text(), "active bytes");

        const missing = await worker.fetch(new Request("https://dl.example.test/not-a-download"), env);
        assert.equal(missing.status, 404);
        assert.equal(missing.headers.get("content-security-policy"), "sandbox; default-src 'none'");
    } finally {
        globalThis.fetch = originalFetch;
    }
});
