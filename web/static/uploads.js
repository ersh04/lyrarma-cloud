/* The upload API accepts control requests only; file bytes use the returned upload URL. */
(function (root) {
  "use strict";

  const pause = (milliseconds) => new Promise((resolve) => setTimeout(resolve, milliseconds));

  async function control(path, method = "GET", body) {
    const response = await fetch(`/uploads${path}`, {
      method, credentials: "same-origin", redirect: "error",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (!response.ok) {
      const error = new Error(response.status === 401 ? "unauthorized" : `http:${response.status}`);
      error.status = response.status;
      throw error;
    }
    return response.json();
  }

  function saved(key) {
    try { return JSON.parse(sessionStorage.getItem(key)); } catch { return null; }
  }

  function remember(key, state) {
    try { sessionStorage.setItem(key, JSON.stringify(state)); } catch { /* Full browser storage disables only upload resumption. */ }
  }

  function forget(key) {
    try { sessionStorage.removeItem(key); } catch { /* Upload completion does not depend on browser storage. */ }
  }

  async function checksum(blob) {
    if (!root.crypto?.subtle) return "";
    const hash = await root.crypto.subtle.digest("SHA-256", await blob.arrayBuffer());
    return btoa(String.fromCharCode(...new Uint8Array(hash)));
  }

  function put(signed, blob, onProgress) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open(signed.method, signed.url);
      xhr.timeout = 30 * 60 * 1000;
      Object.entries(signed.headers).forEach(([name, value]) => xhr.setRequestHeader(name, value));
      xhr.upload.addEventListener("progress", (event) => onProgress(event.loaded));
      xhr.addEventListener("load", () => {
        if (xhr.status >= 200 && xhr.status < 300) resolve(xhr.getResponseHeader("ETag") || "");
        else {
          const error = new Error(`storage:${xhr.status}`);
          error.code = "storage_http";
          error.status = xhr.status;
          reject(error);
        }
      });
      for (const [event, code] of [["error", "storage_network"], ["timeout", "storage_timeout"], ["abort", "storage_aborted"]]) {
        xhr.addEventListener(event, () => {
          const error = new Error("network");
          error.code = code;
          reject(error);
        });
      }
      xhr.send(blob);
    });
  }

  async function retry(work) {
    for (let attempt = 0; ; attempt++) {
      try { return await work(); } catch (error) {
        if (attempt >= 3 || [400, 401, 403, 404, 413, 507].includes(error.status)) throw error;
        await pause(300 * 2 ** attempt + Math.random() * 200);
      }
    }
  }

  async function session(key, file, folder) {
    const previous = saved(key);
    if (previous?.id) {
      try { return { state: previous, info: await control(`/${previous.id}`) }; }
      catch (error) { if (![400, 404, 409].includes(error.status)) throw error; }
    }
    const info = await control("", "POST", { name: file.name, size: file.size, folder_id: folder, content_type: file.type || "application/octet-stream" });
    const state = { id: info.upload.id, parts: {} };
    remember(key, state);
    return { state, info };
  }

  // Skip a part only when its saved digest and opaque ETag both match.
  // Upload the part again if its response was interrupted before saving the ETag.
  async function upload(file, folder, onProgress) {
    const key = `lyrarma-upload:${JSON.stringify([folder, file.name, file.size, file.lastModified])}`;
    let { state, info } = await session(key, file, folder);
    let current = info.upload;
    if (current.status === "completed") { forget(key); onProgress(1); return; }
    if (current.status === "aborted" || current.status === "failed" || Date.parse(current.expires_at) <= Date.now()) {
      forget(key);
      ({ state, info } = await session(key, file, folder));
      current = info.upload;
    }
    if (current.status === "uploading") {
      const { parts } = await control(`/${state.id}/parts`);
      const present = new Map(parts.map((part) => [part.number, part]));
      const loaded = Array(info.part_count).fill(0);
      const progress = (index, bytes) => {
        loaded[index] = bytes;
        onProgress(file.size ? Math.min(1, loaded.reduce((sum, value) => sum + value, 0) / file.size) : 0);
      };
      let next = 0;
      let failure;
      async function worker() {
        while (!failure) {
          const index = next++;
          if (index >= info.part_count) return;
          const start = current.mode === "multipart" ? index * current.part_size : 0;
          const end = current.mode === "multipart" ? Math.min(start + current.part_size, file.size) : file.size;
          const blob = file.slice(start, end);
          try {
            const digest = await checksum(blob);
            if (current.checksum_sha256 && !digest) throw new Error("checksum_unavailable");
            const known = state.parts[index + 1];
            const actual = present.get(index + 1);
            if (digest && known?.digest === digest && actual?.etag && actual.etag === known.etag && actual.size === blob.size) {
              progress(index, blob.size);
              continue;
            }
            const etag = await retry(async () => {
              progress(index, 0);
              const signed = await control(`/${state.id}/parts/${index + 1}`, "POST", { sha256: digest });
              return put(signed, blob, (bytes) => progress(index, Math.min(blob.size, bytes)));
            });
            state.parts[index + 1] = { digest, etag };
            remember(key, state);
            progress(index, blob.size);
          } catch (error) { failure = error; }
        }
      }
      await Promise.all(Array.from({ length: Math.min(info.parallel_parts, info.part_count) }, worker));
      if (failure) throw failure;
    }
    await retry(() => control(`/${state.id}/complete`, "POST", {}));
    forget(key);
    onProgress(1);
  }

  root.LyrarmaUploads = { upload };
})(globalThis);
