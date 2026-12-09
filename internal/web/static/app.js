const form = document.querySelector("#composer");

async function responseError(response) {
  if (response.redirected) return new Error("Сессия истекла. Войдите в сервис заново.");
  return new Error((await response.text()).trim() || "Запрос не выполнен.");
}

const correctionDialog = document.querySelector("#correct-delivery-dialog");
if (correctionDialog) {
  const correctionForm = correctionDialog.querySelector("form");
  const address = correctionForm.elements.address;
  const original = correctionDialog.querySelector("[data-original-address]");
  const feedback = correctionDialog.querySelector("[data-correction-error]");
  const submit = correctionForm.querySelector('button[type="submit"]');
  const cancel = correctionDialog.querySelector("[data-correction-cancel]");
  for (const trigger of document.querySelectorAll("[data-correct-delivery]")) {
    trigger.hidden = false;
    trigger.addEventListener("click", () => {
      correctionForm.action = trigger.dataset.correctDelivery;
      original.textContent = address.value = trigger.dataset.originalAddress;
      feedback.hidden = true;
      correctionDialog.showModal();
      address.focus();
      address.select();
    });
  }
  cancel.addEventListener("click", () => correctionDialog.close());
  correctionDialog.addEventListener("cancel", event => {
    if (submit.disabled) event.preventDefault();
  });
  correctionForm.addEventListener("submit", async event => {
    event.preventDefault();
    if (submit.disabled) return;
    submit.disabled = cancel.disabled = true;
    feedback.hidden = true;
    try {
      const response = await fetch(correctionForm.action, {
        method: "POST",
        body: new URLSearchParams(new FormData(correctionForm)),
      });
      if (!response.ok || response.redirected) throw await responseError(response);
      location.assign((await response.json()).location);
    } catch (error) {
      feedback.textContent = error.message;
      feedback.hidden = false;
      submit.disabled = cancel.disabled = false;
    }
  });
}

async function uploadImage(file, csrf) {
  if (file.size > 3 * 1024 * 1024) throw new Error("Размер изображения превышает 3 МиБ.");
  const body = new FormData();
  body.append("image", file);
  const response = await fetch("/images", {
    method: "POST",
    headers: { "X-CSRF-Token": csrf },
    body,
  });
  if (!response.ok || response.redirected) throw await responseError(response);
  return response.json();
}

function paginatePicker(container, render, feedback) {
  const previous = container.querySelector("[data-picker-prev]");
  const next = container.querySelector("[data-picker-next]");
  let pending = false;
  async function load(url) {
    if (!url || pending) return;
    pending = true;
    previous.disabled = next.disabled = true;
    feedback.hidden = true;
    feedback.classList.remove("is-error");
    try {
      const response = await fetch(url);
      if (!response.ok || response.redirected) throw await responseError(response);
      const data = await response.json();
      render(data.Items || []);
      for (const [button, href] of [[previous, data.Previous], [next, data.Next]]) {
        button.dataset.url = href;
        button.hidden = !href;
      }
    } catch (error) {
      feedback.textContent = error.message;
      feedback.classList.add("is-error");
      feedback.hidden = false;
    } finally {
      pending = false;
      previous.disabled = next.disabled = false;
    }
  }
  for (const button of [previous, next]) {
    button.addEventListener("click", () => load(button.dataset.url));
  }
  return load;
}

document.addEventListener("submit", (event) => {
  const button = event.submitter;
  const message = button?.dataset.confirm;
  if (!message) return;
  if (!window.confirm(message)) {
    event.preventDefault();
    return;
  }
  if (button.dataset.confirmation) {
    button.value = button.dataset.confirmation;
  }
});

const manager = document.querySelector("#image-manager");
if (manager) {
  const input = manager.querySelector("#manager-file");
  const feedback = manager.querySelector("#manager-feedback");
  input.addEventListener("change", async () => {
    const file = input.files[0];
    if (!file) return;
    input.disabled = true;
    feedback.textContent = "Загружаем изображение…";
    feedback.hidden = false;
    try {
      await uploadImage(file, manager.dataset.csrf);
      location.assign("/images");
    } catch (error) {
      feedback.textContent = error.message;
      feedback.classList.add("is-error");
      input.disabled = false;
      input.value = "";
    }
  });
}

if (form) {
  const source = form.elements.body;
  const csrf = form.elements.csrf.value;
  const frame = document.querySelector("#preview-frame");
  const editorImages = document.querySelector("#editor-images");
  const inlineImage = /!\[(?:\\.|[^\]\\\r\n]){0,1024}\]\((\/images\/[0-9a-f-]{36})\)|<img\b[^<>]*?\bsrc\s*=\s*["'](\/images\/[0-9a-f-]{36})["'][^<>]*>/gi;
  const placeholder = document.querySelector("#preview-empty");
  const previewFeedback = document.querySelector("#preview-feedback");
  const editorFeedback = document.querySelector("#editor-feedback");
  function editorError(message) {
    editorFeedback.textContent = message;
    editorFeedback.classList.add("is-error");
  }
  async function convertEditor(format, target, body) {
    const response = await fetch("/editor/convert", {
      method: "POST",
      headers: { "X-CSRF-Token": csrf },
      body: new URLSearchParams({ format, target, body }),
    });
    if (!response.ok || response.redirected) throw await responseError(response);
    editorFeedback.classList.remove("is-error");
    editorFeedback.textContent = "Можно вставить изображение из буфера обмена.";
    return (await response.json()).body;
  }
  const fileInput = document.querySelector("#image-file");
  const send = document.querySelector("#send");
  const gateway = document.querySelector("#gateway");
  const senderProfile = form.elements.sender_profile;
  const senderName = form.elements.sender_name;
  const senderAddress = form.elements.sender_address;
  const manualSender = form.querySelector(".sender-field");
  const audienceCheck = document.querySelector("#check-audience");
  const audienceResult = document.querySelector("#audience-result");
  let refreshTimer;
  let previewRequest;
  let audienceTimer;
  let audienceRequest;
  let uploading = false;
  let visibleImages = "";

  function updateMetadata() {
    document.querySelector("#preview-subject").textContent = form.elements.subject.value.trim() || "Без темы";
    const selected = senderProfile?.selectedOptions[0];
    const address = selected?.value ? selected.dataset.address : senderAddress.value;
    const name = selected?.value ? selected.dataset.name : senderName.value.trim();
    document.querySelector("#preview-from").textContent = name ? name + " · " + address : address;
  }

  function applySenderProfile() {
    const saved = Boolean(senderProfile?.value);
    manualSender.hidden = saved;
    senderName.disabled = saved;
    senderAddress.disabled = saved;
    updateMetadata();
  }

  function applyGateway() {
    if (gateway?.options.length > 1) {
      const addresses = gateway.selectedOptions[0].dataset.addresses.split(",").filter(Boolean);
      const allowed = new Set(addresses);
      for (const option of senderAddress.options) {
        option.hidden = option.disabled = !allowed.has(option.value);
      }
      if (!allowed.has(senderAddress.value)) senderAddress.value = addresses[0] || "";
      if (senderProfile) {
        for (const option of senderProfile.options) {
          option.hidden = option.disabled = Boolean(option.value) && !allowed.has(option.dataset.address);
        }
        if (senderProfile.selectedOptions[0]?.disabled) senderProfile.value = "";
      }
      document.querySelector("#gateway-status").hidden = addresses.length > 0;
    }
    applySenderProfile();
  }

  async function updatePreview() {
    previewRequest?.abort();
    updateMetadata();
    previewFeedback.hidden = true;
    if (!source.value.trim()) {
      frame.hidden = true;
      frame.removeAttribute("srcdoc");
      placeholder.hidden = false;
      return;
    }
    const request = new AbortController();
    previewRequest = request;
    try {
      const response = await fetch("/preview", {
        method: "POST",
        headers: { "X-CSRF-Token": csrf },
        body: new URLSearchParams({
          format: form.elements.format.value, body: source.value, subject: form.elements.subject.value,
          newsletter: form.elements.newsletter.checked ? "on" : "",
          templated: form.elements.templated.checked ? "on" : "", variables: form.elements.variables.value,
        }),
        signal: request.signal,
      });
      if (!response.ok || response.redirected) throw await responseError(response);
      const html = await response.text();
      if (request.signal.aborted) return;
      const subject = response.headers.get("X-Preview-Subject");
      if (subject !== null) {
        document.querySelector("#preview-subject").textContent = new URLSearchParams("subject=" + subject).get("subject") || "Без темы";
      }
      frame.srcdoc = html;
      frame.hidden = false;
      placeholder.hidden = true;
    } catch (error) {
      if (request.signal.aborted) return;
      previewFeedback.textContent = error.message;
      previewFeedback.hidden = false;
    }
  }

  function schedulePreview() {
    previewRequest?.abort();
    clearTimeout(refreshTimer);
    refreshTimer = setTimeout(updatePreview, 400);
  }

  function showEditorImages() {
    const urls = new Set([...source.value.matchAll(inlineImage)].map((match) => match[1] || match[2]));
    const signature = [...urls].join(" ");
    if (signature === visibleImages) return;
    visibleImages = signature;
    editorImages.replaceChildren();
    editorImages.hidden = urls.size === 0;
    for (const url of urls) {
      const item = document.createElement("div");
      const view = document.createElement("a");
      view.href = url;
      view.target = "_blank";
      view.rel = "noopener";
      const image = document.createElement("img");
      image.src = url;
      image.alt = "Открыть вставленное изображение";
      image.loading = "lazy";
      view.append(image);
      const remove = document.createElement("button");
      remove.type = "button";
      remove.className = "button secondary compact";
      remove.textContent = "Убрать из письма";
      remove.addEventListener("click", () => {
        if (rich.active()) {
          rich.removeImage(url);
          return;
        }
        source.value = source.value.replace(inlineImage, (match, markdownURL, htmlURL) => (
          (markdownURL || htmlURL) === url ? "" : match
        ));
        showEditorImages();
        schedulePreview();
      });
      item.append(view, remove);
      editorImages.append(item);
    }
  }

  async function checkAudience() {
    clearTimeout(audienceTimer);
    audienceRequest?.abort();
    const request = new AbortController();
    audienceRequest = request;
    const data = new URLSearchParams({ to: form.elements.to.value, bcc: form.elements.bcc.value });
    for (const group of form.querySelectorAll('input[name="groups"]:checked')) {
      const role = "group_role_" + group.value;
      data.append("groups", group.value);
      data.set(role, form.elements[role].value);
    }
    audienceResult.hidden = false;
    audienceResult.classList.remove("is-error");
    audienceResult.textContent = "Проверяем получателей…";
    try {
      const response = await fetch("/audience-preview", {
        method: "POST",
        headers: { "X-CSRF-Token": csrf },
        body: data,
        signal: request.signal,
      });
      if (!response.ok || response.redirected) throw await responseError(response);
      const totals = await response.json();
      if (request.signal.aborted) return;
      const excluded = totals.Total - totals.Eligible;
      const duration = totals.Duration ? " · отправка без учёта очереди: " + totals.Duration : "";
      audienceResult.textContent = "К отправке: " + totals.Eligible + " из " + totals.Total + duration
        + ". Исключено: " + excluded + " (отписки — " + totals.Unsubscribed + ", жалобы — " + totals.Complaints
        + ", постоянные ошибки — " + totals.HardBounces + ").";
    } catch (error) {
      if (request.signal.aborted) return;
      audienceResult.classList.add("is-error");
      audienceResult.textContent = error.message;
    }
  }

  function scheduleAudience() {
    audienceRequest?.abort();
    clearTimeout(audienceTimer);
    audienceResult.hidden = true;
    if (form.elements.to.value.trim() || form.elements.bcc.value.trim() || form.querySelector('input[name="groups"]:checked')) {
      audienceTimer = setTimeout(checkAudience, 500);
    }
  }

  function insert(value) {
    if (rich.active()) {
      rich.text(value);
      return;
    }
    source.setRangeText(value, source.selectionStart, source.selectionEnd, "end");
    source.focus();
    showEditorImages();
    schedulePreview();
  }

  function insertImage(url, name) {
    const alt = name.replace(/\.[^.]+$/, "") || "Изображение";
    if (rich.active()) {
      const image = document.createElement("img");
      image.setAttribute("src", url);
      image.alt = alt;
      rich.html(image.outerHTML);
      return;
    }
    if (form.elements.format.value === "html") {
      const escaped = alt.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
        .replace(/{/g, "&#123;").replace(/}/g, "&#125;");
      insert('<img src="' + url + '" alt="' + escaped + '">');
    } else {
      const escaped = alt.replace(/[\\[\]]/g, "\\$&").replace(/{/g, "&#123;").replace(/}/g, "&#125;");
      insert("![" + escaped + "](" + url + ")");
    }
  }

  async function upload(file) {
    if (!file || uploading) return;
    uploading = true;
    send.disabled = true;
    editorFeedback.classList.remove("is-error");
    editorFeedback.textContent = "Загружаем изображение…";
    try {
      const { url, name } = await uploadImage(file, csrf);
      insertImage(url, name);
      editorFeedback.textContent = "Изображение вставлено.";
    } catch (error) {
      editorFeedback.textContent = error.message;
      editorFeedback.classList.add("is-error");
    } finally {
      uploading = false;
      send.disabled = false;
      fileInput.value = "";
    }
  }

  const groupPicker = document.querySelector("#group-picker");
  if (groupPicker) {
    const choices = groupPicker.querySelector("[data-picker-items]");
    const selected = document.querySelector("#selected-groups");
    const updateChoices = () => {
      const ids = new Set([...selected.querySelectorAll("input:checked")].map((item) => item.value));
      for (const choice of choices.querySelectorAll("button")) choice.disabled = ids.has(choice.dataset.groupId);
    };
    paginatePicker(groupPicker, (items) => {
      choices.replaceChildren(...items.map((item) => {
        const button = document.createElement("button");
        button.type = "button";
        button.className = "button secondary compact";
        button.dataset.groupId = item.ID;
        button.dataset.groupName = item.Name;
        button.textContent = item.Name + " · " + item.Count;
        return button;
      }));
      updateChoices();
    }, audienceResult);
    choices.addEventListener("click", (event) => {
      const choice = event.target.closest("[data-group-id]");
      if (!choice || choice.disabled) return;
      if (selected.querySelectorAll("input:checked").length >= 100) {
        audienceResult.textContent = "Можно указать до 100 групп.";
        audienceResult.hidden = false;
        return;
      }
      const label = document.createElement("label");
      const input = document.createElement("input");
      input.type = "checkbox";
      input.name = "groups";
      input.value = choice.dataset.groupId;
      input.checked = true;
      const name = document.createElement("span");
      name.textContent = choice.dataset.groupName;
      label.append(input, name);
      const role = document.createElement("select");
      role.name = "group_role_" + input.value;
      role.setAttribute("aria-label", "Поле доставки для группы «" + choice.dataset.groupName + "»");
      role.append(new Option("Кому", "to"), new Option("Скрытая копия", "bcc"));
      const item = document.createElement("div");
      item.className = "selected-group";
      item.append(label, role);
      selected.append(item);
      updateChoices();
      scheduleAudience();
    });
    selected.addEventListener("change", (event) => {
      if (event.target.name === "groups" && !event.target.checked) {
        event.target.closest(".selected-group").remove();
        updateChoices();
      }
    });
    updateChoices();
  }

  const senderPicker = document.querySelector("#sender-picker");
  if (senderPicker) {
    paginatePicker(senderPicker, (items) => {
      const current = senderProfile.selectedOptions[0];
      const manual = senderProfile.options[0];
      senderProfile.replaceChildren(manual);
      if (current.value) senderProfile.append(current);
      for (const item of items) {
        if (String(item.ID) === current.value) continue;
        const option = new Option(item.Name + " · " + item.Address, item.ID);
        option.dataset.name = item.Name;
        option.dataset.address = item.Address;
        senderProfile.append(option);
      }
      senderProfile.value = current.value;
      applyGateway();
    }, editorFeedback);
  }

  const library = document.querySelector("#image-library");
  const imageChoices = library.querySelector("[data-picker-items]");
  const loadLibrary = paginatePicker(library, (items) => {
    imageChoices.replaceChildren();
    if (!items.length) imageChoices.textContent = "Библиотека пуста.";
    for (const item of items) {
      const url = "/images/" + item.ID;
      const button = document.createElement("button");
      button.type = "button";
      button.className = "media-choice button secondary compact";
      const image = document.createElement("img");
      image.src = url;
      image.alt = "";
      image.loading = "lazy";
      const name = document.createElement("span");
      name.className = "media-name";
      name.textContent = item.Name;
      button.title = item.Name;
      button.append(image, name);
      button.addEventListener("click", () => {
        library.close();
        insertImage(url, item.Name);
      });
      imageChoices.append(button);
    }
  }, library.querySelector("[data-picker-error]"));
  document.querySelector("#choose-library").addEventListener("click", () => {
    library.showModal();
    loadLibrary("/pickers/images");
  });
  document.querySelector("#close-library").addEventListener("click", () => library.close());

  source.addEventListener("input", () => {
    showEditorImages();
    schedulePreview();
  });
  source.addEventListener("paste", (event) => {
    const file = [...event.clipboardData.files].find((item) => item.type.startsWith("image/"));
    if (!file) return;
    event.preventDefault();
    upload(file);
  });
  const rich = createRichEditor(form, convertEditor, editorError);
  createEditorFonts(csrf, editorError);
  const emlButton = document.querySelector("#choose-eml");
  const emlFile = document.querySelector("#eml-file");
  emlButton.addEventListener("click", () => emlFile.click());
  emlFile.addEventListener("change", async () => {
    const file = emlFile.files[0];
    emlFile.value = "";
    if (!file || uploading || rich.changing()) return;
    if (file.size > 22 * 1024 * 1024) {
      editorError("Размер файла EML должен быть до 22 МиБ.");
      return;
    }
    const subject = form.elements.subject;
    const before = { subject: subject.value, body: source.value };
    if ((before.subject.trim() || before.body.trim()) &&
        !window.confirm("Заменить текущую тему и текст содержимым файла EML?")) return;
    uploading = emlButton.disabled = send.disabled = true;
    editorFeedback.classList.remove("is-error");
    editorFeedback.textContent = "Импортируем письмо…";
    try {
      const data = new FormData();
      data.append("eml", file);
      const response = await fetch("/editor/import-eml", {
        method: "POST",
        headers: { "X-CSRF-Token": csrf },
        body: data,
      });
      if (!response.ok || response.redirected) throw await responseError(response);
      const email = await response.json();
      if ((subject.value !== before.subject || source.value !== before.body) &&
          !window.confirm("Во время загрузки письмо изменилось. Заменить тему и текст результатом импорта?")) {
        editorFeedback.textContent = "Содержимое редактора сохранено.";
        return;
      }
      subject.value = email.subject;
      rich.loadHTML(email.html);
      const details = [];
      if (email.attachments) details.push("Пропущено вложений — " + email.attachments + ".");
      if (email.skipped_images) details.push("Недоступных изображений — " + email.skipped_images + ".");
      if (email.subject_shortened) details.push("Тема сокращена до 200 символов.");
      editorFeedback.textContent = ["Письмо импортировано.", ...details].join(" ");
    } catch (error) {
      editorError(error.message);
    } finally {
      uploading = emlButton.disabled = send.disabled = false;
    }
  });
  rich.editable.addEventListener("paste", async (event) => {
    event.preventDefault();
    const file = [...event.clipboardData.files].find((item) => item.type.startsWith("image/"));
    if (file) {
      upload(file);
      return;
    }
    const html = event.clipboardData.getData("text/html");
    const text = event.clipboardData.getData("text/plain");
    if (!html) {
      rich.text(text);
      return;
    }
    try {
      rich.html(await convertEditor("html", "html", html));
    } catch (error) {
      editorError(error.message);
    }
  });
  form.elements.subject.addEventListener("input", () => {
    updateMetadata();
    if (form.elements.templated.checked) schedulePreview();
  });
  form.elements.variables.addEventListener("input", schedulePreview);
  senderName.addEventListener("input", updateMetadata);
  senderAddress.addEventListener("change", updateMetadata);
  senderProfile?.addEventListener("change", applySenderProfile);
  gateway?.addEventListener("change", applyGateway);
  form.addEventListener("change", (event) => {
    if (["format", "newsletter", "templated"].includes(event.target.name)) schedulePreview();
    if (event.target.name === "groups" || event.target.name?.startsWith("group_role_")) scheduleAudience();
    if (event.target.name === "schedule") send.textContent = event.target.value ? "Запланировать" : "Поставить в очередь";
  });
  form.addEventListener("submit", (event) => {
    if (uploading || send.disabled || rich.changing()) event.preventDefault();
    else send.disabled = true;
  });
  window.addEventListener("pageshow", () => { if (!uploading) send.disabled = false; });
  document.querySelector("#choose-image").addEventListener("click", () => fileInput.click());
  fileInput.addEventListener("change", () => upload(fileInput.files[0]));
  document.querySelector("#refresh-preview").addEventListener("click", () => {
    clearTimeout(refreshTimer);
    updatePreview();
  });
  createEmojiPicker(document.querySelector(".emoji-picker"), insert);
  applyGateway();
  showEditorImages();
  updatePreview();
  audienceCheck.addEventListener("click", checkAudience);
  form.elements.to.addEventListener("input", scheduleAudience);
  form.elements.bcc.addEventListener("input", scheduleAudience);
  scheduleAudience();
}

const csvInput = document.querySelector("#contact-csv");
if (csvInput) {
  const button = document.querySelector("#choose-contact-csv");
  const feedback = document.querySelector("#csv-feedback");
  const group = csvInput.form;
  const addresses = group.elements.addresses;
  button.addEventListener("click", () => csvInput.click());
  csvInput.addEventListener("change", async () => {
    const file = csvInput.files[0];
    if (!file) return;
    button.disabled = true;
    feedback.hidden = false;
    feedback.classList.remove("is-error");
    feedback.textContent = "Читаем CSV…";
    try {
      const body = new FormData();
      body.append("contacts", file);
      const response = await fetch("/groups/import-csv", {
        method: "POST",
        headers: { "X-CSRF-Token": group.elements.csrf.value },
        body,
      });
      if (!response.ok || response.redirected) throw await responseError(response);
      const result = await response.json();
      const existing = new Set(addresses.value.toLowerCase().split(/[\s,;]+/));
      const imported = result.Addresses || [];
      const added = imported.filter((address) => !existing.has(address));
      if (added.length) addresses.value = [addresses.value.trimEnd(), ...added].filter(Boolean).join("\n");
      const duplicates = result.Duplicates + imported.length - added.length;
      const invalid = result.InvalidLines?.length ? " Строки с ошибками: " + result.InvalidLines.join(", ") + "." : "";
      feedback.textContent = "Добавлено: " + added.length + ". Дубликатов: " + duplicates + ". Неверных адресов: " + result.Invalid + "." + invalid;
    } catch (error) {
      feedback.classList.add("is-error");
      feedback.textContent = error.message;
    } finally {
      csvInput.value = "";
      button.disabled = false;
    }
  });
}
