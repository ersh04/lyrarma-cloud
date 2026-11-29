const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { test } = require("node:test");

const source = fs.readFileSync(path.join(__dirname, "../static/dashboard.js"), "utf8")
  .replace("  initialize();", "  globalThis.hooks = { updateStorageUsage, bindUploadForm, bindFileSelection, updateFileSelection };");
const translations = JSON.parse(fs.readFileSync(path.join(__dirname, "../static/translations.json"), "utf8"));

function setup(language = "en") {
  const elements = new Map();
  function element(id) {
    if (!elements.has(id)) {
      elements.set(id, {
        dataset: {}, style: {}, attributes: {}, handlers: {}, hidden: false,
        classList: { add() {}, remove() {} },
        addEventListener(event, handler) { this.handlers[event] = handler; },
        dispatchEvent(event) { this.handlers[event.type]?.(event); },
        setAttribute(name, value) { this.attributes[name] = value; },
      });
    }
    return elements.get(id);
  }
  const root = element("dashboard");
  const t = translations[language];
  Object.assign(root.dataset, {
    maxUploadMb: "-1", unlimited: t.unlimited, sizeGbUnit: t.size_gb_unit,
    storageOf: t.storage_of, fileTooLargeDetail: t.file_too_large_detail,
    uploadProgress: t.upload_progress, uploadComplete: t.upload_complete,
    uploadRejectedNoLimit: t.upload_rejected_no_limit,
    storageUploadUnavailable: t.storage_upload_unavailable,
    storageUploadTimeout: t.storage_upload_timeout,
    storageUploadRejected: t.storage_upload_rejected,
  });
  let uploads = 0;
  const context = {
    Intl, URL, Error, Event,
    DataTransfer: class {
      constructor() {
        this.files = [];
        this.items = { add: (file) => this.files.push(file) };
      }
    },
    LyrarmaUploads: { async upload(file, folder, progress) { uploads++; progress(1); } }, document: {
      documentElement: { lang: language },
      querySelector: () => root,
      getElementById: element,
    },
    window: { location: { origin: "https://cloud.example.test" } },
    FormData: class { set() {} },
    XMLHttpRequest: class {
      constructor() { this.handlers = {}; this.upload = { addEventListener() {} }; }
      addEventListener(event, handler) { this.handlers[event] = handler; }
      open() {}
      setRequestHeader() {}
      send() { uploads++; this.status = 201; this.handlers.load(); }
    },
  };
  vm.createContext(context);
  vm.runInContext(source, context);
  return { context, element, root, uploads: () => uploads };
}

for (const language of ["ru", "en"]) {
  test(`storage refresh switches between finite and unlimited: ${language}`, () => {
    const { context, element, root } = setup(language);
    const gb = 1024 ** 3;
    const usage = { plan: ["user"], max_storage_size: -1, max_upload_size: -1, used_storage_size: 25 * gb, reserved_storage_size: gb };
    context.hooks.updateStorageUsage(usage);
    assert.equal(element("storageLimit").textContent, translations[language].unlimited);
    assert.equal(element("storageOf").textContent, "·");
    assert.equal(element("storageProgress").hidden, true);
    assert.equal(element("storageLimitUnit").hidden, true);
    assert.equal(element("storageReserved").hidden, false);
    assert.equal(element("storageUsed").textContent, language === "ru" ? "26,00" : "26.00");
    assert.equal(element("uploadLimit").textContent, translations[language].unlimited);
    assert.equal(element("uploadLimitUnit").hidden, true);
    assert.equal(root.dataset.maxUploadMb, "-1");

    context.hooks.updateStorageUsage({ ...usage, max_storage_size: 30 * gb, max_upload_size: gb });
    assert.equal(element("storageProgress").hidden, false);
    assert.equal(element("storageOf").textContent, translations[language].storage_of);
    assert.equal(element("storageLimitUnit").hidden, false);
    assert.equal(element("storageUsage").dataset.state, "warning");
    assert.equal(element("uploadLimitUnit").hidden, false);
    assert.equal(root.dataset.maxUploadMb, "1024");

    context.hooks.updateStorageUsage(usage);
    assert.equal(element("storageProgress").hidden, true);
    assert.equal(element("storageUsage").dataset.state, "normal");
    assert.equal(root.dataset.maxUploadMb, "-1");
  });
}

test("upload validation honors unlimited and refreshed finite limits", async () => {
  for (const limit of [-1, 1]) {
    const { context, element, root, uploads } = setup();
    element("fileInput").files = [{ name: "large.bin", size: 5 * 1024 ** 2 }];
    context.hooks.bindUploadForm();
    root.dataset.maxUploadMb = String(limit);
    await element("uploadForm").handlers.submit({ preventDefault() {} });
    assert.equal(uploads(), limit === -1 ? 1 : 0);
    if (limit === -1) {
      assert.match(context.window.location.href, /\/dashboard\?/);
    } else {
      assert.equal(element("progressBar").style.width, "0%");
      assert.ok(element("progressLabel").textContent.length > 0);
    }
  }
});

test("file selection supports select all, clearing, and canceled deletion", async () => {
  const { context, element, root } = setup();
  root.dataset.selectedFiles = "Selected: {count}";
  const inputs = Array.from({ length: 3 }, () => ({
    checked: false, disabled: false, handlers: {},
    addEventListener(event, handler) { this.handlers[event] = handler; },
    closest() { return { classList: { toggle() {} } }; },
  }));
  context.document.querySelectorAll = (selector) => selector === ".file-selection-checkbox" ? inputs : [];
  context.hooks.bindFileSelection();
  assert.equal(element("deleteSelectedFiles").hidden, true);
  inputs[0].checked = true;
  inputs[0].handlers.change();
  assert.equal(element("selectAllFiles").indeterminate, true);
  assert.equal(element("selectedFileCount").textContent, "Selected: 1");
  assert.equal(element("deleteSelectedFiles").hidden, false);
  element("selectAllFiles").checked = true;
  element("selectAllFiles").handlers.change();
  assert.ok(inputs.every((input) => input.checked));
  assert.equal(element("selectAllFiles").indeterminate, false);
  element("clearFileSelection").handlers.click();
  assert.ok(inputs.every((input) => !input.checked));
  assert.equal(element("selectAllFiles").checked, false);
  assert.equal(element("deleteSelectedFiles").hidden, true);
  inputs[0].checked = true;
  inputs[0].handlers.change();
  context.window.confirm = () => false;
  let requests = 0;
  context.fetch = async () => { requests++; throw new Error("unexpected deletion"); };
  await element("deleteSelectedFiles").handlers.click();
  assert.equal(requests, 0);
  assert.equal(inputs[0].checked, true);
});

for (const language of ["ru", "en"]) {
  for (const [code, key] of [
    ["storage_network", "storage_upload_unavailable"],
    ["storage_timeout", "storage_upload_timeout"],
    ["storage_http", "storage_upload_rejected"],
  ]) {
    test(`upload UI identifies ${code}: ${language}`, async () => {
      const { context, element } = setup(language);
      const file = { name: "file.txt", size: 1024 };
      element("fileInput").files = [file];
      context.fetch = async () => { throw new Error("offline"); };
      context.LyrarmaUploads.upload = async () => {
        const error = new Error("network");
        error.code = code;
        error.status = 403;
        throw error;
      };
      context.hooks.bindUploadForm();
      await element("uploadForm").handlers.submit({ preventDefault() {} });
      assert.equal(element("progressLabel").textContent, translations[language][key].replace("{status}", "403"));
      assert.equal(element("fileInput").files[0], file);
      assert.equal(element("uploadBtn").disabled, false);
    });
  }
}
