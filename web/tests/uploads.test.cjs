const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto } = require("node:crypto");
const { test } = require("node:test");

function environment({ checksums = true, failPart = 0, storageStatus = 500, storageEvent = "", storageURL = (number) => `https://s3.example.test/${number}` } = {}) {
  const stored = new Map();
  const uploaded = new Map();
  const requests = [];
  const puts = [];
  const putTargets = [];
  let state = "uploading";
  let failing = failPart;
  let active = 0;
  let maxActive = 0;
  const info = () => ({ upload: { id: "test-session", mode: "multipart", part_size: 5, status: state, checksum_sha256: checksums, expires_at: new Date(Date.now() + 3600000).toISOString() }, part_count: 3, parallel_parts: 2 });
  const context = {
    crypto: webcrypto, Uint8Array, Blob, btoa, JSON, Date, Math, Map, Error, Promise,
    setTimeout: (callback) => { callback(); return 1; },
    sessionStorage: { getItem: (key) => stored.get(key) || null, setItem: (key, value) => stored.set(key, value), removeItem: (key) => stored.delete(key) },
    async fetch(target, options) {
      requests.push({ target, options });
      const body = options.body ? JSON.parse(options.body) : undefined;
      assert.ok(options.body === undefined || typeof options.body === "string");
      if (target === "/uploads" || target === "/uploads/test-session") return { ok: true, json: async () => info() };
      if (target.endsWith("/parts")) return { ok: true, json: async () => ({ parts: [...uploaded.values()] }) };
      if (target.endsWith("/complete")) {
        assert.equal(uploaded.size, 3);
        state = "completed";
        return { ok: true, json: async () => ({ status: "uploading" }) };
      }
      const number = Number(target.split("/").at(-1));
      if (checksums) assert.match(body.sha256, /^[A-Za-z0-9+/]{43}=$/);
      return { ok: true, json: async () => ({ method: "PUT", url: storageURL(number), headers: { "x-test-checksum": body.sha256 } }) };
    },
    XMLHttpRequest: class {
      constructor() { this.handlers = {}; this.upload = { addEventListener: (_, callback) => { this.progress = callback; } }; }
      open(method, target) { putTargets.push(target); this.number = Number(new URL(target).searchParams.get("partNumber") || target.split("/").at(-1)); assert.equal(method, "PUT"); }
      setRequestHeader() {}
      getResponseHeader() { return `opaque-${this.number}`; }
      addEventListener(name, callback) { this.handlers[name] = callback; }
      send(blob) {
        assert.ok(blob instanceof Blob);
        active++;
        maxActive = Math.max(maxActive, active);
        puts.push(this.number);
        Promise.resolve().then(() => {
          active--;
          if (storageEvent) {
            this.handlers[storageEvent]();
            return;
          }
          this.status = this.number === failing ? storageStatus : 200;
          if (this.status === 200) uploaded.set(this.number, { number: this.number, size: blob.size, etag: `opaque-${this.number}` });
          this.progress({ loaded: blob.size });
          this.handlers.load();
        });
      }
    },
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../static/uploads.js"), "utf8"), context);
  const data = Buffer.from("hello world!");
  const file = { name: "file.bin", size: data.length, lastModified: 1, type: "application/octet-stream", slice: (start, end) => new Blob([data.subarray(start, end)]) };
  return { context, file, puts, putTargets, uploaded, requests, stored, maxActive: () => maxActive, repair: () => { failing = 0; } };
}

test("direct uploader bounds concurrency and keeps file bytes out of control requests", async () => {
  const env = environment();
  const progress = [];
  await env.context.LyrarmaUploads.upload(env.file, "root", (ratio) => progress.push(ratio));
  assert.equal(env.uploaded.size, 3);
  assert.ok(env.maxActive() <= 2);
  assert.equal(progress.at(-1), 1);
  assert.equal(env.stored.size, 0);
});

test("failed parts are retried and a later upload resumes verified existing parts", async () => {
  const env = environment({ failPart: 3 });
  await assert.rejects(env.context.LyrarmaUploads.upload(env.file, "root", () => {}));
  assert.equal(env.puts.filter((number) => number === 3).length, 4);
  assert.equal(env.stored.size, 1);
  assert.equal(env.uploaded.size, 2);
  env.repair();
  env.puts.length = 0;
  await env.context.LyrarmaUploads.upload(env.file, "root", () => {});
  assert.deepEqual(env.puts, [3]);
  assert.equal(env.stored.size, 0);
});

test("changed bytes with the same filename and timestamps are not skipped on resume", async () => {
  const env = environment({ failPart: 3, checksums: false });
  await assert.rejects(env.context.LyrarmaUploads.upload(env.file, "root", () => {}));
  env.repair();
  env.puts.length = 0;
  const replacement = { ...env.file, slice: (start, end) => new Blob([Buffer.alloc(end - start, 120)]) };
  await env.context.LyrarmaUploads.upload(replacement, "root", () => {});
  assert.deepEqual([...env.puts].sort(), [1, 2, 3]);
});

for (const [event, code] of [["error", "storage_network"], ["timeout", "storage_timeout"], ["abort", "storage_aborted"]]) {
  test(`storage ${event} preserves a resumable session and identifies the failing transport`, async () => {
    const env = environment({ storageEvent: event });
    await assert.rejects(env.context.LyrarmaUploads.upload(env.file, "root", () => {}), (error) => {
      assert.equal(error.code, code);
      assert.ok(!error.message.includes("https://"));
      return true;
    });
    assert.equal(env.stored.size, 1);
    assert.ok(!env.requests.some((request) => request.target.endsWith("/complete")));
  });
}

for (const status of [400, 403]) {
  test(`permanent S3 HTTP ${status} errors are not retried`, async () => {
    const env = environment({ failPart: 1, storageStatus: status });
    await assert.rejects(env.context.LyrarmaUploads.upload(env.file, "root", () => {}), (error) => {
      assert.equal(error.code, "storage_http");
      assert.equal(error.status, status);
      return true;
    });
    assert.equal(env.puts.filter((number) => number === 1).length, 1);
  });
}


test("uploader forwards same-origin gateway URLs and escaped multipart parameters unchanged", async () => {
  const target = (number) => `https://cloud.example.test/_s3-upload/private-quarantine/users/owner/files/${"b".repeat(32)}?partNumber=${number}&uploadId=opaque%2Bupload%2Fid%3D%20value&X-Amz-Signature=${"a".repeat(64)}`;
  const env = environment({ storageURL: target });
  await env.context.LyrarmaUploads.upload(env.file, "root", () => {});
  assert.deepEqual([...env.putTargets].sort(), [1, 2, 3].map(target).sort());
  assert.equal(env.uploaded.size, 3);
});
