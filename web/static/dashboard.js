(function () {
  const dashboardRoot = document.querySelector(".dashboard");
  let fileTooltipRow = null;
  let storageUsageUpdating = false;
  let storageSessionExpired = false;
  let openFileMenu = null;
  let fileMenuVersion = 0;
  let deletingSelectedFiles = false;

  function getElement(id) {
    return document.getElementById(id);
  }

  function translate(name, values = {}) {
    let message = dashboardRoot?.dataset[name] || "";
    Object.entries(values).forEach(([key, value]) => {
      message = message.replaceAll(`{${key}}`, String(value));
    });
    return message;
  }

  async function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }

    const helper = document.createElement("textarea");
    helper.value = text;
    helper.setAttribute("readonly", "readonly");
    helper.style.position = "absolute";
    helper.style.left = "-9999px";
    document.body.appendChild(helper);
    helper.select();
    document.execCommand("copy");
    document.body.removeChild(helper);
    return true;
  }

  function formatBytes(bytes) {
    const units = ["B", "KB", "MB", "GB"];
    let index = 0;

    while (bytes >= 1024 && index < units.length - 1) {
      bytes /= 1024;
      index += 1;
    }

    return `${bytes.toFixed(1)} ${units[index]}`;
  }

  function formatStorageGB(bytes) {
    let gigabytes = bytes / (1024 ** 3);
    let prefix = "";
    if (gigabytes > 0 && gigabytes < 0.01) {
      prefix = "<";
      gigabytes = 0.01;
    }
    return prefix + new Intl.NumberFormat(document.documentElement.lang || "en", {
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
      useGrouping: false,
    }).format(gigabytes);
  }

  function updateStorageUsage(limits) {
    const meter = getElement("storageUsage");
    if (!meter || ![limits.max_storage_size, limits.used_storage_size, limits.reserved_storage_size].every(Number.isFinite) ||
        (limits.max_storage_size <= 0 && limits.max_storage_size !== -1) || limits.used_storage_size < 0 || limits.reserved_storage_size < 0) {
      return;
    }
    const used = limits.used_storage_size + limits.reserved_storage_size;
    const unlimited = limits.max_storage_size === -1;
    const percent = unlimited ? 0 : Math.min(100, used / limits.max_storage_size * 100);
    const usedGB = formatStorageGB(used);
    const limitGB = unlimited ? translate("unlimited") : formatStorageGB(limits.max_storage_size);
    getElement("storageUsed").textContent = usedGB;
    getElement("storageOf").textContent = unlimited ? "·" : translate("storageOf");
    getElement("storageLimit").textContent = limitGB;
    getElement("storageLimitUnit").hidden = unlimited;
    getElement("storageReservedSize").textContent = formatStorageGB(limits.reserved_storage_size);
    getElement("storagePlanName").textContent = Array.isArray(limits.plan) ? limits.plan.join(", ") : "";
    getElement("storageAmounts").hidden = false;
    getElement("storagePlan").hidden = false;
    getElement("storageReserved").hidden = limits.reserved_storage_size === 0;
    getElement("storageUnavailable").hidden = true;
    getElement("storageFill").style.width = `${percent}%`;
    meter.dataset.state = percent >= 100 ? "full" : percent >= 80 ? "warning" : "normal";
    const progress = getElement("storageProgress");
    progress.hidden = unlimited;
    progress.setAttribute("aria-valuenow", String(percent));
    progress.setAttribute("aria-valuetext", `${usedGB} ${translate("sizeGbUnit")} ${translate("storageOf")} ${limitGB}${unlimited ? "" : ` ${translate("sizeGbUnit")}`}`);
    if (Number.isFinite(limits.max_upload_size) && (limits.max_upload_size === -1 || limits.max_upload_size > 0)) {
      const maxUploadMb = limits.max_upload_size === -1 ? -1 : limits.max_upload_size / (1024 ** 2);
      dashboardRoot.dataset.maxUploadMb = String(maxUploadMb);
      getElement("uploadLimit").textContent = maxUploadMb === -1 ? translate("unlimited") : String(maxUploadMb);
      getElement("uploadLimitUnit").hidden = maxUploadMb === -1;
    }
  }

  async function refreshStorageUsage() {
    if (storageUsageUpdating || storageSessionExpired || !getElement("storageUsage")) {
      return;
    }
    storageUsageUpdating = true;
    try {
      const response = await fetch("/storage/usage", { cache: "no-store" });
      if (response.redirected || response.status === 401) {
        storageSessionExpired = true;
      } else if (response.ok) {
        updateStorageUsage(await response.json());
      }
    } catch {
    } finally {
      storageUsageUpdating = false;
    }
  }

  function watchStorageUsage() {
    const poll = async () => {
      if (!document.hidden) {
        await refreshStorageUsage();
      }
      if (!storageSessionExpired) {
        window.setTimeout(poll, 10000);
      }
    };
    window.setTimeout(poll, 10000);
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) {
        refreshStorageUsage();
      }
    });
  }

  function describeSelectedFiles(files) {
    if (!files.length) {
      return "";
    }

    if (files.length === 1) {
      return `<strong>${files[0].name}</strong><br/><span class="dropzone__hint">${formatBytes(files[0].size)}</span>`;
    }

    const totalBytes = files.reduce((sum, file) => sum + file.size, 0);
    return `<strong>${translate("selectedFiles", { count: files.length })}</strong><br/><span class="dropzone__hint">${translate("totalSize", { size: formatBytes(totalBytes) })}</span>`;
  }

  function uniqueFiles(files) {
    const seen = new Set();
    return files.filter((file) => {
      const key = [file.name, file.size, file.lastModified, file.type, file.webkitRelativePath].join("\u0000");
      if (seen.has(key)) {
        return false;
      }
      seen.add(key);
      return true;
    });
  }

  function setSelectedFolder(folderId) {
    const uploadFolderId = getElement("uploadFolderId");
    const normalizedFolderId = folderId || "root";

    if (uploadFolderId) {
      uploadFolderId.value = normalizedFolderId;
    }

    document.querySelectorAll(".folder-item").forEach((item) => {
      item.classList.toggle("folder-item--selected", item.dataset.folderId === normalizedFolderId);
    });
  }

  function openFolder(folderId) {
    const normalizedFolderId = folderId || "root";
    const url = new URL(window.location.href);
    url.searchParams.set("folder_id", normalizedFolderId);
    window.location.href = url.toString();
  }

  function togglePermission(fileId, isPublic, folderId) {
    const url = new URL(`${window.location.origin}/change_permission/${encodeURIComponent(fileId)}`);
    url.searchParams.set("is_file_public", String(Boolean(isPublic)));
    url.searchParams.set("folder_id", folderId || "root");

    return fetch(url.toString(), {
      method: "GET",
      headers: {
        "X-Requested-With": "XMLHttpRequest",
      },
      redirect: "follow",
    });
  }

  function toggleFolderPermission(folderId, isPublic, currentFolderId) {
    const url = new URL(`${window.location.origin}/folders/change_permission/${encodeURIComponent(folderId)}`);
    url.searchParams.set("is_folder_public", String(Boolean(isPublic)));
    url.searchParams.set("folder_id", currentFolderId || "root");

    return fetch(url.toString(), {
      method: "GET",
      headers: {
        "X-Requested-With": "XMLHttpRequest",
      },
      redirect: "follow",
    });
  }

  function deleteFolder(folderId, currentFolderId) {
    const url = new URL(`${window.location.origin}/folders/delete/${encodeURIComponent(folderId)}`);
    url.searchParams.set("folder_id", currentFolderId || "root");

    return fetch(url.toString(), {
      method: "POST",
      headers: {
        "X-Requested-With": "XMLHttpRequest",
      },
      redirect: "follow",
    });
  }

  function bindFolderItems() {
    document.querySelectorAll(".folder-item").forEach((item) => {
      const deleteForm = item.querySelector("form");
      if (deleteForm) {
        deleteForm.addEventListener("click", (event) => {
          event.stopPropagation();
        });

        deleteForm.addEventListener("submit", async (event) => {
          event.preventDefault();
          event.stopPropagation();

          const folderId = item.dataset.folderId || "";
          const currentFolderId = dashboardRoot?.dataset.currentFolderId || "root";
          const folderName = item.dataset.folderName || translate("folderFallback");

          const confirmed = window.confirm(translate("confirmDeleteFolder", { name: folderName }));
          if (!confirmed) {
            return;
          }

          const submitButton = deleteForm.querySelector('button[type="submit"]');
          if (submitButton) {
            submitButton.disabled = true;
          }

          try {
            const response = await deleteFolder(folderId, currentFolderId);
            if (!response.ok) {
              throw new Error(`HTTP ${response.status}`);
            }

            item.remove();
            refreshStorageUsage();
          } catch (error) {
            if (submitButton) {
              submitButton.disabled = false;
            }
            alert(translate("errorDeleteFolderRetry"));
          }
        });
      }

      const selectFolder = () => {
        const folderId = item.dataset.folderId || "";
        setSelectedFolder(folderId);
        openFolder(folderId);
      };

      item.addEventListener("click", selectFolder);
      item.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          selectFolder();
        }
      });
    });
  }

  function bindPermissionSwitches() {
    document.querySelectorAll(".permission-switch__input").forEach((input) => {
      input.addEventListener("change", () => {
        if (input.disabled) {
          return;
        }
        const fileId = input.dataset.fileId;
        const folderId = input.dataset.folderId || "root";
        const folderPermissionId = input.dataset.folderId;
        const currentFolderId = input.dataset.currentFolderId || "root";

        if (fileId) {
          const fileRow = document.querySelector(`.file-table__row[data-file-id="${CSS.escape(fileId)}"]`);
          input.disabled = true;
          const nextState = input.checked;
          togglePermission(fileId, nextState, folderId)
            .then((response) => {
              if (!response.ok) {
                throw new Error(`HTTP ${response.status}`);
              }

              const shareButton = document.querySelector(`.file-table__share-btn[data-file-id="${CSS.escape(fileId)}"]`);
              if (shareButton) {
                shareButton.dataset.isPublic = String(nextState);
              }
              const accessLabel = fileRow?.querySelector(".file-access-label");
              if (accessLabel) {
                accessLabel.textContent = translate(nextState ? "public" : "private");
              }
            })
            .catch(() => {
              input.checked = !nextState;
              alert(translate("errorFilePermissionRetry"));
            })
            .finally(() => {
              input.disabled = fileRow?.dataset.fileStatus !== "approved";
            });
          return;
        }

        if (folderPermissionId) {
          input.disabled = true;
          const nextState = input.checked;
          toggleFolderPermission(folderPermissionId, nextState, currentFolderId)
            .then((response) => {
              if (!response.ok) {
                throw new Error(`HTTP ${response.status}`);
              }
            })
            .catch(() => {
              input.checked = !nextState;
              alert(translate("errorFolderPermissionRetry"));
            })
            .finally(() => {
              input.disabled = false;
            });
          return;
        }
      });

      const switchRoot = input.closest(".permission-switch");
      if (switchRoot) {
        switchRoot.addEventListener("click", (event) => {
          event.stopPropagation();
        });
      }
    });
  }

  function bindShareButtons() {
    document.querySelectorAll(".file-table__share-btn").forEach((button) => {
      button.addEventListener("click", async () => {
        if (button.disabled) {
          return;
        }
        closeFileMenu();
        const isPublic = button.dataset.isPublic === "true";
        if (!isPublic) {
          alert(translate("shareMakePublicFirst"));
          return;
        }

        const publicUrl = new URL(button.dataset.publicUrl || "/", window.location.origin).toString();

        try {
          await copyText(publicUrl);
          alert(translate("shareLinkCopied"));
        } catch (error) {
          window.prompt(translate("copyLinkPrompt"), publicUrl);
        }
      });
    });
  }

  function bindFileDeleteForms() {
    document.querySelectorAll('form.inline-form[action^="/delete/"]').forEach((deleteForm) => {
      deleteForm.addEventListener("submit", async (event) => {
        event.preventDefault();
        if (deletingSelectedFiles) {
          return;
        }
        const row = deleteForm.closest("tr");
        const fileNameEl = row?.querySelector(".file-table__name-text");
        const fileName = fileNameEl?.textContent?.trim() || translate("fileFallback");

        const confirmed = window.confirm(translate("confirmDeleteFile", { name: fileName }));
        if (!confirmed) {
          return;
        }

        deletingSelectedFiles = true;
        closeFileMenu();
        updateFileSelection();
        const submitButton = deleteForm.querySelector('button[type="submit"]');
        if (submitButton) {
          submitButton.disabled = true;
          submitButton.dataset.deleting = "true";
        }

        try {
          await deleteFileRow(row);
          refreshStorageUsage();
        } catch (error) {
          if (submitButton) {
            submitButton.disabled = false;
            delete submitButton.dataset.deleting;
          }
          alert(translate("errorDeleteFileRetry"));
        } finally {
          deletingSelectedFiles = false;
          updateFileSelection();
        }
      });
    });
  }

  function closeFileMenu(restoreFocus = false) {
    fileMenuVersion++;
    if (!openFileMenu) {
      return;
    }
    const { panel, button, parent, nextSibling } = openFileMenu;
    panel.hidden = true;
    parent.insertBefore(panel, nextSibling);
    button.setAttribute("aria-expanded", "false");
    openFileMenu = null;
    if (restoreFocus && button.isConnected && !button.disabled) {
      button.focus({ preventScroll: true });
    }
  }

  function bindFileMenus() {
    document.querySelectorAll(".file-table__more-btn").forEach((button) => {
      button.addEventListener("click", () => {
        if (button.disabled) {
          return;
        }
        const panel = getElement(button.getAttribute("aria-controls"));
        const wasOpen = openFileMenu?.button === button;
        closeFileMenu();
        if (!panel || wasOpen) {
          return;
        }
        const version = fileMenuVersion;
        window.requestAnimationFrame(() => {
          if (version !== fileMenuVersion || !button.isConnected || button.disabled) {
            return;
          }
          hideFileTooltip();
          const parent = panel.parentNode;
          const nextSibling = panel.nextSibling;
          document.body.appendChild(panel);
          panel.hidden = false;
          button.setAttribute("aria-expanded", "true");
          openFileMenu = { button, panel, parent, nextSibling };
          const anchor = button.getBoundingClientRect();
          const bounds = panel.getBoundingClientRect();
          const below = anchor.bottom + 6;
          const top = below + bounds.height > window.innerHeight - 8 ? anchor.top - bounds.height - 6 : below;
          panel.style.left = `${Math.max(8, Math.min(anchor.right - bounds.width, window.innerWidth - bounds.width - 8))}px`;
          panel.style.top = `${Math.max(8, Math.min(top, window.innerHeight - bounds.height - 8))}px`;
          panel.querySelector('a[href], button:not(:disabled), input:not(:disabled)')?.focus({ preventScroll: true });
        });
      });
    });
    document.addEventListener("click", (event) => {
      if (openFileMenu && !openFileMenu.panel.contains(event.target) && !openFileMenu.button.contains(event.target)) {
        closeFileMenu();
      }
    });
    document.addEventListener("focusin", (event) => {
      if (openFileMenu && !openFileMenu.panel.contains(event.target) && event.target !== openFileMenu.button) {
        closeFileMenu();
      }
    });
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape" && openFileMenu) {
        event.preventDefault();
        closeFileMenu(true);
      }
      if (event.key === "Tab" && openFileMenu) {
        const controls = Array.from(openFileMenu.panel.querySelectorAll('a[href], button:not(:disabled), input:not(:disabled)'));
        if (event.shiftKey && event.target === controls[0]) {
          event.preventDefault();
          closeFileMenu(true);
        } else if (!event.shiftKey && event.target === controls[controls.length - 1]) {
          event.preventDefault();
          const deleteButton = openFileMenu.parent.querySelector(".file-table__delete-btn");
          closeFileMenu();
          deleteButton?.focus();
        }
      }
    });
    document.querySelectorAll(".file-table__download-btn").forEach((link) => link.addEventListener("click", () => closeFileMenu()));
    window.addEventListener("resize", () => closeFileMenu());
    window.addEventListener("scroll", (event) => {
      if (openFileMenu && event.target !== openFileMenu.panel) {
        closeFileMenu();
      }
    }, true);
  }

  function fileSelectionInputs() {
    return Array.from(document.querySelectorAll(".file-selection-checkbox"));
  }

  function updateFileSelection() {
    const inputs = fileSelectionInputs();
    const selected = inputs.filter((input) => input.checked);
    const selectAll = getElement("selectAllFiles");
    if (!selectAll) {
      return;
    }
    selectAll.checked = inputs.length > 0 && selected.length === inputs.length;
    selectAll.indeterminate = selected.length > 0 && selected.length < inputs.length;
    selectAll.disabled = deletingSelectedFiles || inputs.length === 0;
    getElement("selectedFileCount").textContent = selected.length ? translate("selectedFiles", { count: selected.length }) : "";
    ["clearFileSelection", "deleteSelectedFiles"].forEach((id) => {
      const button = getElement(id);
      button.hidden = selected.length === 0;
      button.disabled = deletingSelectedFiles;
    });
    inputs.forEach((input) => {
      input.disabled = deletingSelectedFiles;
      input.closest(".file-table__row").classList.toggle("file-table__row--selected", input.checked);
    });
    document.querySelectorAll(".file-table__delete-btn").forEach((button) => {
      button.disabled = deletingSelectedFiles || button.dataset.deleting === "true";
    });
  }

  async function deleteFileRow(row) {
    const form = row.querySelector('form[action^="/delete/"]');
    const response = await fetch(form.action, {
      method: "POST",
      headers: { "X-Requested-With": "XMLHttpRequest" },
      redirect: "follow",
    });
    if (response.status === 401 || (response.redirected && new URL(response.url).pathname === "/login")) {
      window.location.href = "/login?expired=1";
      throw new Error("unauthorized");
    }
    if (!response.ok) {
      throw new Error(`HTTP ${response.status}`);
    }
    if (openFileMenu?.button.closest(".file-table__row") === row) {
      closeFileMenu();
    }
    if (fileTooltipRow === row) {
      hideFileTooltip();
    }
    row.remove();
    updateFileSelection();
    if (!document.querySelector(".file-table__row")) {
      document.querySelector(".card--table")?.remove();
      document.querySelector(".file-selection-toolbar")?.remove();
      const workspace = document.querySelector(".file-manager__content");
      if (workspace && !document.querySelector(".empty-state.card")) {
        const emptyState = document.createElement("div");
        emptyState.className = "empty-state card";
        const icon = document.createElement("div");
        icon.className = "empty-state__icon";
        icon.textContent = "📭";
        const text = document.createElement("p");
        text.className = "empty-state__text";
        text.textContent = translate("emptyFilesText");
        const hint = document.createElement("p");
        hint.className = "empty-state__hint";
        hint.textContent = translate("emptyFilesHint");
        emptyState.append(icon, text, hint);
        workspace.appendChild(emptyState);
      }
    }
  }

  function bindFileSelection() {
    const selectAll = getElement("selectAllFiles");
    if (!selectAll) {
      return;
    }
    fileSelectionInputs().forEach((input) => input.addEventListener("change", updateFileSelection));
    selectAll.addEventListener("change", () => {
      fileSelectionInputs().forEach((input) => { input.checked = selectAll.checked; });
      updateFileSelection();
    });
    getElement("clearFileSelection").addEventListener("click", () => {
      fileSelectionInputs().forEach((input) => { input.checked = false; });
      updateFileSelection();
    });
    getElement("deleteSelectedFiles").addEventListener("click", async () => {
      const selected = fileSelectionInputs().filter((input) => input.checked).map((input) => input.closest(".file-table__row"));
      if (deletingSelectedFiles || !selected.length || !window.confirm(translate("confirmDeleteSelectedFiles", { count: selected.length }))) {
        return;
      }
      deletingSelectedFiles = true;
      closeFileMenu();
      updateFileSelection();
      let failed = false;
      try {
        for (const row of selected) {
          try {
            await deleteFileRow(row);
          } catch (error) {
            failed = true;
            if (error.message === "unauthorized") {
              break;
            }
          }
        }
      } finally {
        deletingSelectedFiles = false;
        updateFileSelection();
        refreshStorageUsage();
      }
      if (failed) {
        alert(translate("errorDeleteSelectedFiles"));
      }
    });
    updateFileSelection();
  }

  function bindUploadForm() {
    const dropzone = getElement("dropzone");
    const fileInput = getElement("fileInput");
    const dropText = getElement("dropzoneText");
    const form = getElement("uploadForm");
    const uploadBtn = getElement("uploadBtn");
    const progressWrap = getElement("progressWrap");
    const progressBar = getElement("progressBar");
    const progressLbl = getElement("progressLabel");
    const uploadFolderId = getElement("uploadFolderId");

    if (!dashboardRoot || !dropzone || !fileInput || !dropText || !form || !uploadBtn || !progressWrap || !progressBar || !progressLbl || !uploadFolderId || form.dataset.uploadBound === "true") {
      return;
    }
    form.dataset.uploadBound = "true";

    fileInput.addEventListener("change", () => {
      const selectedFiles = uniqueFiles(Array.from(fileInput.files || []));
      if (selectedFiles.length > 0) {
        dropText.innerHTML = describeSelectedFiles(selectedFiles);
      }
    });

    dropzone.addEventListener("dragover", (event) => {
      event.preventDefault();
      dropzone.classList.add("dropzone--active");
    });

    ["dragleave", "dragend"].forEach((evt) => {
      dropzone.addEventListener(evt, () => dropzone.classList.remove("dropzone--active"));
    });

    dropzone.addEventListener("drop", (event) => {
      event.preventDefault();
      dropzone.classList.remove("dropzone--active");

      if (event.dataTransfer.files.length > 0) {
        const dt = new DataTransfer();
        Array.from(event.dataTransfer.files).forEach((file) => {
          dt.items.add(file);
        });
        fileInput.files = dt.files;
        fileInput.dispatchEvent(new Event("change"));
      }
    });

    form.addEventListener("submit", async (event) => {
      event.preventDefault();

      if (form.dataset.uploading === "true") {
        return;
      }

      const selectedFiles = uniqueFiles(Array.from(fileInput.files || []));
      if (!selectedFiles.length) {
        fileInput.click();
        return;
      }

      const maxUploadMb = Number(dashboardRoot.dataset.maxUploadMb || "1024");
      const maxUploadBytes = maxUploadMb === -1 ? Infinity : Math.max(1, maxUploadMb) * 1024 * 1024;
      for (const selectedFile of selectedFiles) {
        if (selectedFile.size > maxUploadBytes) {
          progressWrap.hidden = false;
          progressBar.style.width = "0%";
          progressLbl.textContent = translate("fileTooLargeDetail", { size: formatBytes(selectedFile.size), limit: maxUploadMb });
          return;
        }
      }

      form.dataset.uploading = "true";
      uploadBtn.disabled = true;
      progressWrap.hidden = false;

      const totalBytes = selectedFiles.reduce((sum, file) => sum + file.size, 0);
      const uploadedRatios = new Array(selectedFiles.length).fill(0);
      const completedFiles = new Array(selectedFiles.length).fill(false);

      const updateProgress = (fileName) => {
        const uploadedBytes = selectedFiles.reduce(
          (sum, file, index) => sum + file.size * uploadedRatios[index],
          0,
        );
        const pct = totalBytes > 0 ? Math.min(99, Math.round((uploadedBytes / totalBytes) * 100)) : 0;
        progressBar.style.width = `${pct}%`;
        progressLbl.textContent = translate("uploadProgress", { progress: pct, name: fileName });
      };

      const uploadFile = async (selectedFile, fileIndex) => {
        await globalThis.LyrarmaUploads.upload(selectedFile, uploadFolderId.value || "root", (ratio) => {
          uploadedRatios[fileIndex] = ratio;
          updateProgress(selectedFile.name);
        });
        completedFiles[fileIndex] = true;
      };

      const uploadBatch = async () => {
        let nextIndex = 0;
        let firstError = null;

        const worker = async () => {
          while (true) {
            if (firstError) {
              return;
            }

            const fileIndex = nextIndex;
            nextIndex += 1;
            if (fileIndex >= selectedFiles.length) {
              return;
            }

            try {
              await uploadFile(selectedFiles[fileIndex], fileIndex);
            } catch (error) {
              if (!firstError) {
                firstError = error;
              }
              return;
            }
          }
        };

        const workerCount = Math.min(1, selectedFiles.length);
        await Promise.all(Array.from({ length: workerCount }, () => worker()));

        if (firstError) {
          throw firstError;
        }
      };

      try {
        await uploadBatch();

        progressBar.style.width = "100%";
        progressLbl.textContent = translate("uploadComplete", { count: selectedFiles.length });

        const redirectUrl = new URL("/dashboard", window.location.origin);
        redirectUrl.searchParams.set("folder_id", uploadFolderId.value || "root");
        if (selectedFiles.length === 1) {
          redirectUrl.searchParams.set("uploaded", selectedFiles[0].name);
        }
        window.location.href = redirectUrl.toString();
      } catch (error) {
        const errorMessage = String(error && error.message || "");
        refreshStorageUsage();
        if (errorMessage === "unauthorized") {
          window.location.href = "/login?expired=1";
          return;
        }

        const remainingFiles = selectedFiles.filter((_, index) => !completedFiles[index]);
        if (remainingFiles.length > 0) {
          const remainingSelection = new DataTransfer();
          remainingFiles.forEach((file) => remainingSelection.items.add(file));
          fileInput.files = remainingSelection.files;
          fileInput.dispatchEvent(new Event("change"));
        }

        if (errorMessage.startsWith("limit:")) {
          const fileName = errorMessage.slice("limit:".length);
          progressLbl.textContent = translate(maxUploadMb === -1 ? "uploadRejectedNoLimit" : "uploadRejected", { name: fileName, limit: maxUploadMb });
        } else if (error?.code === "storage_http") {
          progressLbl.textContent = translate("storageUploadRejected", { status: error.status });
        } else if (error?.code === "storage_timeout") {
          progressLbl.textContent = translate("storageUploadTimeout");
        } else if (error?.code === "storage_network" || error?.code === "storage_aborted") {
          progressLbl.textContent = translate("storageUploadUnavailable");
        } else if (errorMessage === "network") {
          progressLbl.textContent = translate("networkError");
        } else {
          progressLbl.textContent = translate("uploadError");
        }
        delete form.dataset.uploading;
        uploadBtn.disabled = false;
      }
    });
  }

  function hideFileTooltip() {
    const tooltip = getElement("fileStatusTooltip");
    if (tooltip) {
      tooltip.hidden = true;
    }
    fileTooltipRow = null;
  }

  function showFileTooltip(row, x, y) {
    const tooltip = getElement("fileStatusTooltip");
    if (!tooltip) {
      return;
    }
    const pending = row.dataset.fileStatus === "uploading" || row.dataset.fileStatus === "scanning";
    fileTooltipRow = row;
    tooltip.textContent = translate(pending ? "fileScanPending" : "fileUnavailable");
    tooltip.hidden = false;
    const bounds = tooltip.getBoundingClientRect();
    const left = Math.max(8, Math.min(x + 12, window.innerWidth - bounds.width - 8));
    const top = y + 16 + bounds.height > window.innerHeight - 8 ? y - bounds.height - 12 : y + 16;
    tooltip.style.left = `${left}px`;
    tooltip.style.top = `${Math.max(8, top)}px`;
  }

  function bindFileTooltips() {
    const tooltipRow = (target) => {
      if (!(target instanceof Element) || target.closest('form[action^="/delete/"], .file-selection-label')) {
        return null;
      }
      return target.closest(".file-table__row--unavailable");
    };
    const pointerTooltip = (event) => {
      const row = tooltipRow(event.target);
      if (row) {
        showFileTooltip(row, event.clientX, event.clientY);
      } else {
        hideFileTooltip();
      }
    };
    document.addEventListener("pointerover", pointerTooltip, true);
    document.addEventListener("pointermove", pointerTooltip, true);
    document.addEventListener("pointerout", (event) => {
      if (!event.relatedTarget) {
        hideFileTooltip();
      }
    }, true);
    document.addEventListener("focusin", (event) => {
      const row = tooltipRow(event.target);
      if (row) {
        const bounds = row.getBoundingClientRect();
        showFileTooltip(row, bounds.left, bounds.bottom);
      } else {
        hideFileTooltip();
      }
    });
    document.addEventListener("focusout", hideFileTooltip);
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape") {
        hideFileTooltip();
      }
    });
    window.addEventListener("scroll", hideFileTooltip, true);
    window.addEventListener("blur", hideFileTooltip);
  }

  function setFileStatus(row, status) {
    const approved = status === "approved";
    const pending = status === "uploading" || status === "scanning";
    const unavailableTitle = translate(pending ? "fileScanPending" : "fileUnavailable");
    row.dataset.fileStatus = status;
    row.classList.toggle("file-table__row--unavailable", !approved);
    row.setAttribute("aria-busy", String(pending));
    if (approved) {
      row.removeAttribute("aria-describedby");
      row.removeAttribute("tabindex");
    } else {
      row.setAttribute("aria-describedby", "fileStatusTooltip");
      row.setAttribute("tabindex", "0");
    }

    const nameCell = row.querySelector(".file-table__name");
    const typeLabel = row.querySelector(".file-table__type code");
    const menuButton = row.querySelector(".file-table__more-btn");
    const menu = getElement(menuButton.getAttribute("aria-controls"));
    const permissionSwitch = menu.querySelector(".permission-switch");
    menuButton.disabled = !approved;
    if (approved) {
      menuButton.title = translate("moreFileActions");
    } else {
      menuButton.removeAttribute("title");
      if (openFileMenu?.button === menuButton) {
        closeFileMenu();
      }
    }
    menu.querySelector(".permission-switch__input").disabled = !approved;
    const shareButton = menu.querySelector(".file-table__share-btn");
    shareButton.disabled = !approved;

    const downloadButton = menu.querySelector(".file-table__download-btn");
    if (approved) {
      nameCell.title = row.querySelector(".file-table__name-text").textContent;
      typeLabel.title = typeLabel.textContent;
      permissionSwitch.title = translate("access");
      shareButton.title = translate("share");
      downloadButton.title = translate("download");
      downloadButton.href = downloadButton.dataset.downloadUrl;
      downloadButton.removeAttribute("aria-disabled");
      downloadButton.removeAttribute("role");
      downloadButton.removeAttribute("tabindex");
    } else {
      [nameCell, typeLabel, permissionSwitch, shareButton, downloadButton].forEach((element) => element.removeAttribute("title"));
      downloadButton.removeAttribute("href");
      downloadButton.setAttribute("aria-disabled", "true");
      downloadButton.setAttribute("role", "link");
      downloadButton.setAttribute("tabindex", "-1");
    }
    if (fileTooltipRow === row) {
      if (approved || !row.isConnected) {
        hideFileTooltip();
      } else {
        getElement("fileStatusTooltip").textContent = unavailableTitle;
      }
    }
  }

  function watchFileScans() {
    const pendingRows = () => Array.from(document.querySelectorAll(
      '.file-table__row[data-file-status="uploading"], .file-table__row[data-file-status="scanning"]',
    ));

    const poll = async () => {
      const rows = pendingRows();
      if (!rows.length) {
        return;
      }
      let sessionExpired = false;
      try {
        if (!document.hidden) {
          const url = new URL("/files/status", window.location.origin);
          url.searchParams.set("folder_id", dashboardRoot.dataset.currentFolderId || "root");
          url.searchParams.set("offset", new URL(window.location.href).searchParams.get("offset") || "0");
          const response = await fetch(url, { cache: "no-store" });
          if (response.redirected || response.status === 401) {
            sessionExpired = true;
            return;
          }
          if (response.ok) {
            const result = await response.json();
            const files = new Map((result.files || []).map((file) => [file.id, file]));
            rows.forEach((row) => {
              const file = files.get(row.dataset.fileId);
              if (file && row.isConnected) {
                setFileStatus(row, file.status);
              }
            });
          }
        }
      } catch {
      } finally {
        if (!sessionExpired && pendingRows().length) {
          window.setTimeout(poll, 2000);
        }
      }
    };

    if (pendingRows().length) {
      window.setTimeout(poll, 2000);
    }
  }

  function initialize() {
    if (!dashboardRoot) {
      return;
    }

    bindFolderItems();
    bindPermissionSwitches();
    bindShareButtons();
    bindFileMenus();
    bindFileSelection();
    bindFileDeleteForms();
    bindFileTooltips();
    bindUploadForm();
    watchFileScans();
    watchStorageUsage();
    setSelectedFolder(dashboardRoot.dataset.currentFolderId || "root");
  }

  initialize();
})();
